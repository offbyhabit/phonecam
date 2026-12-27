package discovery

import (
	"context"
	"encoding/json"
	"log"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	DefaultPort    = 9001
	beaconInterval = 2 * time.Second
	deviceTTL      = 10 * time.Second
)

// HostBeacon is broadcast by the Linux Go backend on UDP :9001.
type HostBeacon struct {
	Service    string `json:"service"`
	Host       string `json:"host"`
	IP         string `json:"ip"`
	WSPort     int    `json:"wsPort"`
	IngestPort int    `json:"ingestPort"`
}

// PhoneBeacon is broadcast by the Android companion app on UDP :9001.
type PhoneBeacon struct {
	Service string `json:"service"`
	Device  string `json:"device"`
	IP      string `json:"ip"`
}

// DiscoveredDevice represents an active Android phone seen on the LAN.
type DiscoveredDevice struct {
	Device   string    `json:"device"`
	IP       string    `json:"ip"`
	LastSeen time.Time `json:"lastSeen"`
}

// Service manages UDP :9001 host beacon broadcasting and phone beacon discovery.
type Service struct {
	port       int
	wsPort     int
	ingestPort int
	hostName   string

	mu        sync.RWMutex
	devices   map[string]DiscoveredDevice
	listeners []chan []DiscoveredDevice
}

// NewService creates a LAN discovery Service.
func NewService(port, wsPort, ingestPort int) *Service {
	if port <= 0 {
		port = DefaultPort
	}
	host, _ := os.Hostname()
	if host == "" {
		host = "phonecam-linux"
	}
	return &Service{
		port:       port,
		wsPort:     wsPort,
		ingestPort: ingestPort,
		hostName:   host,
		devices:    make(map[string]DiscoveredDevice),
	}
}

// CurrentHostBeacon returns the host beacon payload with the current primary LAN IP.
func (s *Service) CurrentHostBeacon() HostBeacon {
	return HostBeacon{
		Service:    "phonecam",
		Host:       s.hostName,
		IP:         PrimaryLANIP(),
		WSPort:     s.wsPort,
		IngestPort: s.ingestPort,
	}
}

// Devices returns active discovered Android phones sorted by device name then IP.
func (s *Service) Devices() []DiscoveredDevice {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshotLocked()
}

// Subscribe registers a listener notified whenever discovered phones change.
func (s *Service) Subscribe() chan []DiscoveredDevice {
	ch := make(chan []DiscoveredDevice, 8)
	s.mu.Lock()
	s.listeners = append(s.listeners, ch)
	s.mu.Unlock()
	return ch
}

// Unsubscribe removes a listener channel.
func (s *Service) Unsubscribe(ch chan []DiscoveredDevice) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, l := range s.listeners {
		if l == ch {
			s.listeners = append(s.listeners[:i], s.listeners[i+1:]...)
			close(ch)
			return
		}
	}
}

// Start binds UDP :9001 and runs the broadcaster, listener, and expiration loops.
func (s *Service) Start(ctx context.Context) error {
	addr := &net.UDPAddr{IP: net.IPv4zero, Port: s.port}
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		return err
	}
	log.Printf("[discovery] UDP LAN discovery active on :%d (host=%s ip=%s)", s.port, s.hostName, PrimaryLANIP())

	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	// Receive phone beacons
	go s.readLoop(ctx, conn)

	// Broadcast host beacon + prune stale phones every 2s
	go s.broadcastLoop(ctx, conn)

	return nil
}

func (s *Service) readLoop(ctx context.Context, conn *net.UDPConn) {
	buf := make([]byte, 2048)
	for {
		n, remote, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		s.HandlePacket(buf[:n], remote.IP.String())
	}
}

// HandlePacket parses an incoming UDP beacon packet (exported for unit tests).
func (s *Service) HandlePacket(data []byte, remoteIP string) {
	var beacon PhoneBeacon
	if err := json.Unmarshal(data, &beacon); err != nil {
		return
	}
	if beacon.Service != "phonecam-android" {
		return
	}
	ip := strings.TrimSpace(beacon.IP)
	if ip == "" || ip == "0.0.0.0" {
		ip = remoteIP
	}
	if ip == "" {
		return
	}
	name := strings.TrimSpace(beacon.Device)
	if name == "" {
		name = "Android Phone"
	}

	s.mu.Lock()
	prev, exists := s.devices[ip]
	s.devices[ip] = DiscoveredDevice{
		Device:   name,
		IP:       ip,
		LastSeen: time.Now(),
	}
	changed := !exists || prev.Device != name
	snap := s.snapshotLocked()
	listeners := append([]chan []DiscoveredDevice(nil), s.listeners...)
	s.mu.Unlock()

	if changed {
		log.Printf("[discovery] Phone discovered: %s (%s)", name, ip)
		notifyListeners(listeners, snap)
	}
}

func (s *Service) broadcastLoop(ctx context.Context, conn *net.UDPConn) {
	dst := &net.UDPAddr{IP: net.IPv4bcast, Port: s.port}
	s.sendBeacon(conn, dst)

	ticker := time.NewTicker(beaconInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.sendBeacon(conn, dst)
			s.pruneExpired(time.Now())
		}
	}
}

func (s *Service) sendBeacon(conn *net.UDPConn, dst *net.UDPAddr) {
	payload, err := json.Marshal(s.CurrentHostBeacon())
	if err != nil {
		return
	}
	_, _ = conn.WriteToUDP(payload, dst)
}

func (s *Service) pruneExpired(now time.Time) {
	s.mu.Lock()
	changed := false
	for ip, dev := range s.devices {
		if now.Sub(dev.LastSeen) > deviceTTL {
			delete(s.devices, ip)
			changed = true
		}
	}
	var snap []DiscoveredDevice
	var listeners []chan []DiscoveredDevice
	if changed {
		snap = s.snapshotLocked()
		listeners = append([]chan []DiscoveredDevice(nil), s.listeners...)
	}
	s.mu.Unlock()

	if changed {
		notifyListeners(listeners, snap)
	}
}

func (s *Service) snapshotLocked() []DiscoveredDevice {
	out := make([]DiscoveredDevice, 0, len(s.devices))
	for _, d := range s.devices {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Device != out[j].Device {
			return out[i].Device < out[j].Device
		}
		return out[i].IP < out[j].IP
	})
	return out
}

func notifyListeners(listeners []chan []DiscoveredDevice, snap []DiscoveredDevice) {
	for _, ch := range listeners {
		select {
		case ch <- snap:
		default:
		}
	}
}

// PrimaryLANIP returns the host's best non-loopback IPv4 address for LAN communication.
func PrimaryLANIP() string {
	// Routing lookup via UDP dial (no packets transmitted).
	if c, err := net.Dial("udp4", "192.0.2.1:80"); err == nil {
		if ua, ok := c.LocalAddr().(*net.UDPAddr); ok && ua.IP != nil && !ua.IP.IsLoopback() {
			_ = c.Close()
			return ua.IP.String()
		}
		_ = c.Close()
	}

	ifaces, err := net.Interfaces()
	if err != nil {
		return "127.0.0.1"
	}
	for _, iface := range ifaces {
		if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 != nil && !v4.IsLoopback() {
				return v4.String()
			}
		}
	}
	return "127.0.0.1"
}

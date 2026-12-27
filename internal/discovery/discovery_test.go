package discovery

import (
	"encoding/json"
	"testing"
	"time"
)

func TestHostBeaconAndPhoneDiscovery(t *testing.T) {
	svc := NewService(9001, 8090, 9000)

	beacon := svc.CurrentHostBeacon()
	if beacon.Service != "phonecam" || beacon.WSPort != 8090 || beacon.IngestPort != 9000 {
		t.Fatalf("unexpected host beacon: %+v", beacon)
	}

	sub := svc.Subscribe()
	defer svc.Unsubscribe(sub)

	raw, _ := json.Marshal(PhoneBeacon{
		Service: "phonecam-android",
		Device:  "Xiaomi 25069PTEBG",
		IP:      "",
	})
	svc.HandlePacket(raw, "192.168.0.6")

	// Ignore non-android beacons
	svc.HandlePacket([]byte(`{"service":"phonecam","ip":"192.168.0.7"}`), "192.168.0.7")

	select {
	case list := <-sub:
		if len(list) != 1 || list[0].Device != "Xiaomi 25069PTEBG" || list[0].IP != "192.168.0.6" {
			t.Fatalf("unexpected discovered list: %+v", list)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for discovery notification")
	}

	// Verify pruning expired devices
	svc.pruneExpired(time.Now().Add(deviceTTL + time.Second))
	if got := svc.Devices(); len(got) != 0 {
		t.Fatalf("expected devices pruned, got %+v", got)
	}
}

package dev.phonecam.app.network

import android.content.Context
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.net.wifi.WifiManager
import android.os.Build
import dev.phonecam.app.model.DiscoveredHost
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import org.json.JSONObject
import java.net.DatagramPacket
import java.net.DatagramSocket
import java.net.Inet4Address
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.NetworkInterface
import java.net.SocketTimeoutException
import java.util.concurrent.ConcurrentHashMap

/**
 * Zero-config LAN discovery over UDP port 9001 running strictly on Dispatchers.IO.
 * Acquires WifiManager.MulticastLock only while actively scanning.
 */
class LanDiscoveryClient(
    private val context: Context,
    private val onHostsChanged: (List<DiscoveredHost>) -> Unit,
    private val onVpnChanged: (Boolean) -> Unit,
    private val onLog: (String) -> Unit
) {
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private val hosts = ConcurrentHashMap<String, DiscoveredHost>()

    private var scanJob: Job? = null
    private var beaconJob: Job? = null
    private var multicastLock: WifiManager.MulticastLock? = null

    fun isWifiConnected(): Boolean {
        return runCatching {
            val cm = context.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
                ?: return false
            val active = cm.activeNetwork
            if (active != null) {
                val caps = cm.getNetworkCapabilities(active)
                if (caps != null && caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI)) {
                    return true
                }
            }
            @Suppress("DEPRECATION")
            cm.allNetworks.any { net ->
                val caps = cm.getNetworkCapabilities(net)
                caps != null &&
                    caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) &&
                    caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
            }
        }.getOrDefault(false)
    }

    fun isVpnActive(): Boolean {
        return runCatching {
            val cm = context.getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
                ?: return false
            val active = cm.activeNetwork
            if (active != null) {
                val caps = cm.getNetworkCapabilities(active)
                if (caps != null && caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN)) {
                    return true
                }
            }
            @Suppress("DEPRECATION")
            cm.allNetworks.any { net ->
                cm.getNetworkCapabilities(net)?.hasTransport(NetworkCapabilities.TRANSPORT_VPN) == true
            }
        }.getOrDefault(false)
    }

    fun startScanning(broadcastPresence: Boolean) {
        stopScanning()
        onVpnChanged(isVpnActive())

        val wifiMgr = context.applicationContext.getSystemService(Context.WIFI_SERVICE) as? WifiManager
        val lock = runCatching {
            wifiMgr?.createMulticastLock("phonecam-lan")?.apply {
                setReferenceCounted(false)
                acquire()
            }
        }.getOrNull()
        multicastLock = lock

        scanJob = scope.launch {
            var socket: DatagramSocket? = null
            try {
                socket = DatagramSocket(null).apply {
                    reuseAddress = true
                    broadcast = true
                    soTimeout = 1000
                    bind(InetSocketAddress(DISCOVERY_PORT))
                }
                onLog("UDP :$DISCOVERY_PORT discovery listening")
                val buf = ByteArray(2048)

                while (isActive) {
                    onVpnChanged(isVpnActive())
                    try {
                        val pkt = DatagramPacket(buf, buf.size)
                        socket.receive(pkt)
                        val jsonStr = String(pkt.data, 0, pkt.length, Charsets.UTF_8)
                        parseHostBeacon(jsonStr, pkt.address?.hostAddress)
                    } catch (_: SocketTimeoutException) {
                        pruneStaleHosts()
                    }
                }
            } catch (e: Exception) {
                onLog("UDP discovery stopped: ${e.message}")
            } finally {
                runCatching { socket?.close() }
                releaseMulticastLock()
            }
        }

        if (broadcastPresence) {
            beaconJob = scope.launch {
                val deviceName = "${Build.MANUFACTURER} ${Build.MODEL}".trim()
                while (isActive) {
                    sendPhoneBeacon(deviceName)
                    delay(BEACON_INTERVAL_MS)
                }
            }
        }
    }

    fun stopScanning() {
        scanJob?.cancel()
        beaconJob?.cancel()
        scanJob = null
        beaconJob = null
        releaseMulticastLock()
    }

    fun destroy() {
        stopScanning()
        scope.cancel()
    }

    private fun releaseMulticastLock() {
        runCatching {
            multicastLock?.let {
                if (it.isHeld) it.release()
            }
        }
        multicastLock = null
    }

    private fun parseHostBeacon(raw: String, remoteIp: String?) {
        runCatching {
            val obj = JSONObject(raw)
            if (obj.optString("service") != "phonecam") return
            val ip = obj.optString("ip").trim().ifBlank { remoteIp ?: "" }
            if (ip.isBlank() || ip == "127.0.0.1") return

            val host = obj.optString("host").trim().ifBlank { ip }
            val wsPort = obj.optInt("wsPort", 8090)
            val ingestPort = obj.optInt("ingestPort", 9000)

            val prev = hosts[ip]
            val item = DiscoveredHost(
                host = host,
                ip = ip,
                wsPort = wsPort,
                ingestPort = ingestPort,
                lastSeenMs = System.currentTimeMillis()
            )
            hosts[ip] = item
            if (prev == null || prev.host != host) {
                onLog("Host found: $host ($ip)")
                emitHosts()
            }
        }
    }

    private fun pruneStaleHosts() {
        val now = System.currentTimeMillis()
        var removed = false
        for ((ip, entry) in hosts) {
            if (now - entry.lastSeenMs > HOST_TTL_MS) {
                hosts.remove(ip)
                removed = true
            }
        }
        if (removed) emitHosts()
    }

    private fun emitHosts() {
        val sorted = hosts.values.sortedWith(compareBy({ it.host }, { it.ip }))
        onHostsChanged(sorted)
    }

    private fun sendPhoneBeacon(deviceName: String) {
        runCatching {
            val ip = localWifiIpv4()
            val payload = JSONObject().apply {
                put("service", "phonecam-android")
                put("device", deviceName)
                put("ip", ip)
            }.toString().toByteArray(Charsets.UTF_8)

            DatagramSocket().use { sock ->
                sock.broadcast = true
                val target = InetAddress.getByName("255.255.255.255")
                sock.send(DatagramPacket(payload, payload.size, target, DISCOVERY_PORT))
            }
        }
    }

    private fun localWifiIpv4(): String {
        return runCatching {
            val ifaces = NetworkInterface.getNetworkInterfaces() ?: return ""
            for (iface in ifaces) {
                if (!iface.isUp || iface.isLoopback) continue
                for (addr in iface.inetAddresses) {
                    if (addr is Inet4Address && !addr.isLoopbackAddress) {
                        return addr.hostAddress ?: ""
                    }
                }
            }
            ""
        }.getOrDefault("")
    }

    companion object {
        const val DISCOVERY_PORT = 9001
        private const val BEACON_INTERVAL_MS = 2000L
        private const val HOST_TTL_MS = 10_000L
    }
}

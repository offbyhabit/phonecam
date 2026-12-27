package dev.phonecam.app

import android.Manifest
import android.content.Context
import android.content.pm.PackageManager
import android.hardware.camera2.CameraManager
import android.os.Bundle
import android.view.Surface
import android.view.WindowManager
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.core.content.ContextCompat
import androidx.lifecycle.lifecycleScope
import dev.phonecam.app.camera.LensDiscovery
import dev.phonecam.app.camera.VideoStreamPipeline
import dev.phonecam.app.model.CameraControls
import dev.phonecam.app.model.DiscoveredHost
import dev.phonecam.app.model.LensCandidate
import dev.phonecam.app.model.LensType
import dev.phonecam.app.model.PhoneTelemetry
import dev.phonecam.app.model.ResolutionPreset
import dev.phonecam.app.model.StreamState
import dev.phonecam.app.model.TransportMode
import dev.phonecam.app.model.VideoCodec
import dev.phonecam.app.network.ControlWebSocketClient
import dev.phonecam.app.network.LanDiscoveryClient
import dev.phonecam.app.prefs.SettingsRepository
import dev.phonecam.app.telemetry.DeviceMonitor
import dev.phonecam.app.ui.MainScreen
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

class MainActivity : ComponentActivity() {
    private lateinit var prefs: SettingsRepository
    private lateinit var cameraManager: CameraManager
    private lateinit var deviceMonitor: DeviceMonitor
    private lateinit var pipeline: VideoStreamPipeline
    private lateinit var wsClient: ControlWebSocketClient
    private lateinit var lanDiscovery: LanDiscoveryClient

    private var hasPermission by mutableStateOf(false)
    private var streamState by mutableStateOf(StreamState.IDLE)
    private var wsConnected by mutableStateOf(false)
    private var errorMessage by mutableStateOf<String?>(null)
    private val debugLogs = mutableStateListOf<String>()
    private var discoveredHosts by mutableStateOf<List<DiscoveredHost>>(emptyList())
    private var isScanningLan by mutableStateOf(false)
    private var vpnActive by mutableStateOf(false)

    private var transport by mutableStateOf(TransportMode.USB)
    private var hostIp by mutableStateOf("192.168.0.7")
    private var activeLens by mutableStateOf(LensType.REAR_MAIN)
    private var availableLenses by mutableStateOf<Map<LensType, LensCandidate>>(emptyMap())
    private var resolution by mutableStateOf(ResolutionPreset.FHD_30)
    private var codec by mutableStateOf(VideoCodec.H264)
    private var dimScreen by mutableStateOf(false)
    private var controls by mutableStateOf(CameraControls())
    private var telemetry by mutableStateOf(PhoneTelemetry())
    @Volatile
    private var previewSurface: Surface? = null

    private val timeFmt = SimpleDateFormat("HH:mm:ss", Locale.US)

    private val permissionLauncher = registerForActivityResult(
        ActivityResultContracts.RequestPermission()
    ) { granted ->
        hasPermission = granted
        if (granted) {
            appendLog("Camera permission granted")
            if (errorMessage == "ERR: camera denied") errorMessage = null
            discoverLensesSafely()
        } else {
            appendLog("ERR: camera permission denied")
            errorMessage = "ERR: camera denied"
            streamState = StreamState.ERROR
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        window.addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)

        prefs = SettingsRepository(this)
        cameraManager = getSystemService(Context.CAMERA_SERVICE) as CameraManager
        deviceMonitor = DeviceMonitor(this)

        transport = prefs.transportMode
        hostIp = prefs.hostIp
        activeLens = prefs.lensType
        resolution = prefs.resolutionPreset
        codec = prefs.codec
        dimScreen = prefs.dimScreen
        applyScreenDim(dimScreen)

        hasPermission = ContextCompat.checkSelfPermission(
            this,
            Manifest.permission.CAMERA
        ) == PackageManager.PERMISSION_GRANTED

        if (hasPermission) {
            discoverLensesSafely()
        } else {
            appendLog("Requesting camera permission")
            permissionLauncher.launch(Manifest.permission.CAMERA)
        }

        pipeline = VideoStreamPipeline(
            context = applicationContext,
            cameraManager = cameraManager,
            onStats = { fps, mbps ->
                runOnUiThread {
                    telemetry = telemetry.copy(actualFps = fps, actualBitrateMbps = mbps)
                    if (fps > 0f && streamState != StreamState.LIVE) {
                        streamState = StreamState.LIVE
                        errorMessage = null
                    }
                }
            },
            onLog = { msg -> appendLog(msg) },
            onError = { msg ->
                runOnUiThread {
                    errorMessage = msg
                    if (streamState != StreamState.IDLE) {
                        streamState = StreamState.ERROR
                    }
                }
            }
        )

        wsClient = ControlWebSocketClient(
            onConnected = {
                runOnUiThread {
                    wsConnected = true
                    if (errorMessage?.startsWith("ERR: ws") == true) {
                        errorMessage = null
                    }
                }
            },
            onDisconnected = { err ->
                runOnUiThread {
                    wsConnected = false
                    if (err != null && streamState != StreamState.LIVE) {
                        errorMessage = err
                    }
                }
            },
            onLog = { msg -> appendLog(msg) },
            onControlsUpdate = { nextControls ->
                runOnUiThread {
                    controls = nextControls
                    if (streamState == StreamState.LIVE || streamState == StreamState.CONNECTING) {
                        pipeline.updateControls(nextControls, resolution.fps)
                    }
                }
            },
            onLensSwitch = { nextLens ->
                runOnUiThread {
                    switchLens(nextLens)
                }
            }
        )

        wsClient.connect(prefs.effectiveHost(), prefs.wsPort)

        lanDiscovery = LanDiscoveryClient(
            context = applicationContext,
            onHostsChanged = { list ->
                runOnUiThread {
                    discoveredHosts = list
                }
            },
            onVpnChanged = { active ->
                runOnUiThread {
                    vpnActive = active
                }
            },
            onLog = { msg -> appendLog(msg) }
        )
        if (transport == TransportMode.WIFI) {
            isScanningLan = true
            lanDiscovery.startScanning(broadcastPresence = true)
        } else {
            vpnActive = lanDiscovery.isVpnActive()
        }

        lifecycleScope.launch(Dispatchers.IO) {
            while (isActive) {
                val battery = deviceMonitor.readBatteryPercent()
                val thermal = deviceMonitor.readThermalStatus()
                val snapshot = telemetry.copy(
                    batteryPercent = battery,
                    thermalStatus = thermal,
                    width = resolution.width,
                    height = resolution.height,
                    activeLens = activeLens
                )
                runOnUiThread {
                    telemetry = snapshot
                }
                if (wsConnected) {
                    wsClient.sendTelemetry(
                        snapshot,
                        streaming = streamState == StreamState.LIVE || streamState == StreamState.CONNECTING
                    )
                }
                delay(2000)
            }
        }

        setContent {
            MainScreen(
                streamState = streamState,
                wsConnected = wsConnected,
                errorMessage = errorMessage,
                debugLogs = debugLogs,
                discoveredHosts = discoveredHosts,
                isScanningLan = isScanningLan,
                vpnActive = vpnActive,
                transport = transport,
                hostIp = hostIp,
                activeLens = activeLens,
                availableLenses = availableLenses,
                resolution = resolution,
                codec = codec,
                telemetry = telemetry,
                dimScreen = dimScreen,
                hasCameraPermission = hasPermission,
                onPreviewSurfaceChanged = { surface ->
                    previewSurface = surface
                },
                onTransportChange = { next ->
                    transport = next
                    prefs.transportMode = next
                    errorMessage = null
                    appendLog("Transport -> ${next.label} (${prefs.effectiveHost()})")
                    if (next == TransportMode.WIFI) {
                        isScanningLan = true
                        lanDiscovery.startScanning(broadcastPresence = true)
                    } else {
                        isScanningLan = false
                        lanDiscovery.stopScanning()
                    }
                    wsClient.connect(prefs.effectiveHost(), prefs.wsPort)
                    if (streamState == StreamState.LIVE || streamState == StreamState.CONNECTING) {
                        restartStream()
                    }
                },
                onHostIpChange = { ip ->
                    hostIp = ip
                    prefs.hostIp = ip
                },
                onSelectDiscoveredHost = { host ->
                    hostIp = host.ip
                    prefs.hostIp = host.ip
                    prefs.wsPort = host.wsPort
                    prefs.streamPort = host.ingestPort
                    errorMessage = null
                    appendLog("Selected host ${host.host} (${host.ip})")
                    wsClient.connect(host.ip, host.wsPort)
                    if (streamState == StreamState.LIVE || streamState == StreamState.CONNECTING) {
                        restartStream()
                    } else {
                        startStream()
                    }
                },
                onToggleLanScan = {
                    if (isScanningLan) {
                        isScanningLan = false
                        lanDiscovery.stopScanning()
                        appendLog("LAN scan stopped")
                    } else {
                        isScanningLan = true
                        lanDiscovery.startScanning(broadcastPresence = transport == TransportMode.WIFI)
                    }
                },
                onLensChange = { lens ->
                    switchLens(lens)
                },
                onResolutionChange = { preset ->
                    resolution = preset
                    prefs.resolutionPreset = preset
                    appendLog("Format -> ${preset.label}")
                    if (streamState == StreamState.LIVE || streamState == StreamState.CONNECTING) {
                        restartStream()
                    }
                },
                onCodecChange = { nextCodec ->
                    codec = nextCodec
                    prefs.codec = nextCodec
                    appendLog("Codec -> ${nextCodec.label}")
                    if (streamState == StreamState.LIVE || streamState == StreamState.CONNECTING) {
                        restartStream()
                    }
                },
                onDimScreenChange = { dim ->
                    dimScreen = dim
                    prefs.dimScreen = dim
                    applyScreenDim(dim)
                },
                onToggleStream = {
                    if (streamState == StreamState.LIVE || streamState == StreamState.CONNECTING) {
                        stopStream()
                    } else {
                        startStream()
                    }
                },
                onRequestPermission = {
                    permissionLauncher.launch(Manifest.permission.CAMERA)
                }
            )
        }
    }

    private fun discoverLensesSafely() {
        runCatching {
            availableLenses = LensDiscovery.discover(cameraManager)
            appendLog("Lenses detected: ${availableLenses.keys.joinToString { it.label }}")
        }.onFailure { err ->
            appendLog("ERR: lens scan failed (${err.message})")
        }
    }

    private fun appendLog(line: String) {
        val stamped = "${timeFmt.format(Date())} $line"
        runOnUiThread {
            debugLogs.add(stamped)
            while (debugLogs.size > 10) {
                debugLogs.removeAt(0)
            }
        }
    }

    private fun switchLens(nextLens: LensType) {
        if (nextLens == activeLens) return
        activeLens = nextLens
        prefs.lensType = nextLens
        appendLog("Lens -> ${nextLens.label}")
        if (streamState == StreamState.LIVE || streamState == StreamState.CONNECTING) {
            restartStream()
        }
    }

    private fun startStream() {
        if (transport == TransportMode.WIFI) {
            vpnActive = lanDiscovery.isVpnActive()
            if (!lanDiscovery.isWifiConnected()) {
                errorMessage = "ERR: No Wi-Fi connection"
                streamState = StreamState.ERROR
                appendLog("ERR: No Wi-Fi connection")
                return
            }
        }

        if (ContextCompat.checkSelfPermission(this, Manifest.permission.CAMERA) != PackageManager.PERMISSION_GRANTED) {
            hasPermission = false
            errorMessage = "ERR: camera denied"
            streamState = StreamState.ERROR
            appendLog("ERR: camera permission denied")
            permissionLauncher.launch(Manifest.permission.CAMERA)
            return
        }

        if (availableLenses.isEmpty()) {
            discoverLensesSafely()
        }

        val candidate = availableLenses[activeLens]
            ?: availableLenses[LensType.REAR_MAIN]
            ?: availableLenses.values.firstOrNull()
        if (candidate == null) {
            errorMessage = "ERR: no camera found"
            streamState = StreamState.ERROR
            appendLog("ERR: no camera hardware found")
            return
        }

        errorMessage = null
        streamState = StreamState.CONNECTING
        val targetHost = prefs.effectiveHost()
        val targetStreamPort = prefs.streamPort
        val targetWsPort = prefs.wsPort
        val selectedPreset = resolution
        val selectedCodec = codec
        val activeControls = controls
        val surface = previewSurface

        wsClient.connect(targetHost, targetWsPort)
        lifecycleScope.launch(Dispatchers.IO) {
            try {
                pipeline.start(
                    cameraId = candidate.cameraId,
                    preset = selectedPreset,
                    codec = selectedCodec,
                    host = targetHost,
                    port = targetStreamPort,
                    controls = activeControls,
                    localPreviewSurface = surface
                )
            } catch (t: Throwable) {
                appendLog("ERR: startStream ${t.javaClass.simpleName}: ${t.message}")
                runOnUiThread {
                    errorMessage = "ERR: ${t.message?.take(28) ?: "stream failed"}"
                    streamState = StreamState.ERROR
                }
            }
        }
    }

    private fun restartStream() {
        lifecycleScope.launch(Dispatchers.IO) {
            runCatching { pipeline.stop() }
            runOnUiThread {
                startStream()
            }
        }
    }

    private fun stopStream() {
        lifecycleScope.launch(Dispatchers.IO) {
            runCatching { pipeline.stop() }
        }
        streamState = StreamState.IDLE
        errorMessage = null
        appendLog("Stream stopped")
    }

    private fun applyScreenDim(dim: Boolean) {
        runCatching {
            val lp = window.attributes
            lp.screenBrightness = if (dim) 0.01f else WindowManager.LayoutParams.BRIGHTNESS_OVERRIDE_NONE
            window.attributes = lp
        }
    }

    override fun onDestroy() {
        super.onDestroy()
        runCatching { pipeline.stop() }
        runCatching { lanDiscovery.destroy() }
        runCatching { wsClient.destroy() }
    }
}

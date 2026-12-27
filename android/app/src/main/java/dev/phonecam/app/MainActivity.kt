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
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.core.content.ContextCompat
import androidx.lifecycle.lifecycleScope
import dev.phonecam.app.camera.LensDiscovery
import dev.phonecam.app.camera.VideoStreamPipeline
import dev.phonecam.app.model.CameraControls
import dev.phonecam.app.model.LensCandidate
import dev.phonecam.app.model.LensType
import dev.phonecam.app.model.PhoneTelemetry
import dev.phonecam.app.model.ResolutionPreset
import dev.phonecam.app.model.StreamState
import dev.phonecam.app.model.TransportMode
import dev.phonecam.app.model.VideoCodec
import dev.phonecam.app.network.ControlWebSocketClient
import dev.phonecam.app.prefs.SettingsRepository
import dev.phonecam.app.telemetry.DeviceMonitor
import dev.phonecam.app.ui.MainScreen
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch

class MainActivity : ComponentActivity() {
    private lateinit var prefs: SettingsRepository
    private lateinit var cameraManager: CameraManager
    private lateinit var deviceMonitor: DeviceMonitor
    private lateinit var pipeline: VideoStreamPipeline
    private lateinit var wsClient: ControlWebSocketClient

    private var hasPermission by mutableStateOf(false)
    private var streamState by mutableStateOf(StreamState.IDLE)
    private var wsConnected by mutableStateOf(false)
    private var errorMessage by mutableStateOf<String?>(null)

    private var transport by mutableStateOf(TransportMode.USB)
    private var hostIp by mutableStateOf("192.168.1.100")
    private var activeLens by mutableStateOf(LensType.REAR_MAIN)
    private var availableLenses by mutableStateOf<Map<LensType, LensCandidate>>(emptyMap())
    private var resolution by mutableStateOf(ResolutionPreset.FHD_60)
    private var codec by mutableStateOf(VideoCodec.H264)
    private var dimScreen by mutableStateOf(false)
    private var controls by mutableStateOf(CameraControls())
    private var telemetry by mutableStateOf(PhoneTelemetry())
    private var previewSurface: Surface? = null

    private val permissionLauncher = registerForActivityResult(
        ActivityResultContracts.RequestPermission()
    ) { granted ->
        hasPermission = granted
        if (granted) {
            availableLenses = LensDiscovery.discover(cameraManager)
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
            availableLenses = LensDiscovery.discover(cameraManager)
        } else {
            permissionLauncher.launch(Manifest.permission.CAMERA)
        }

        pipeline = VideoStreamPipeline(
            cameraManager = cameraManager,
            onStats = { fps, mbps ->
                runOnUiThread {
                    telemetry = telemetry.copy(actualFps = fps, actualBitrateMbps = mbps)
                    if (fps > 0f && streamState == StreamState.CONNECTING) {
                        streamState = StreamState.LIVE
                    }
                }
            },
            onError = { msg ->
                runOnUiThread {
                    errorMessage = msg
                    streamState = StreamState.ERROR
                }
            }
        )

        wsClient = ControlWebSocketClient(
            onConnected = {
                runOnUiThread {
                    wsConnected = true
                    if (streamState == StreamState.ERROR) errorMessage = null
                }
            },
            onDisconnected = { err ->
                runOnUiThread {
                    wsConnected = false
                    if (err != null && streamState == StreamState.IDLE) {
                        errorMessage = err
                    }
                }
            },
            onControlsUpdate = { nextControls ->
                runOnUiThread {
                    controls = nextControls
                    pipeline.updateControls(nextControls, resolution.fps)
                }
            },
            onLensSwitch = { nextLens ->
                runOnUiThread {
                    switchLens(nextLens)
                }
            }
        )

        wsClient.connect(prefs.effectiveHost(), prefs.wsPort)

        lifecycleScope.launch {
            while (isActive) {
                val battery = deviceMonitor.readBatteryPercent()
                val thermal = deviceMonitor.readThermalStatus()
                telemetry = telemetry.copy(
                    batteryPercent = battery,
                    thermalStatus = thermal,
                    width = resolution.width,
                    height = resolution.height,
                    activeLens = activeLens
                )
                if (wsConnected) {
                    wsClient.sendTelemetry(
                        telemetry,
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
                    val changed = previewSurface !== surface
                    previewSurface = surface
                    if (changed && (streamState == StreamState.LIVE || streamState == StreamState.CONNECTING)) {
                        restartStream()
                    }
                },
                onTransportChange = { next ->
                    transport = next
                    prefs.transportMode = next
                    wsClient.connect(prefs.effectiveHost(), prefs.wsPort)
                    if (streamState == StreamState.LIVE || streamState == StreamState.CONNECTING) {
                        restartStream()
                    }
                },
                onHostIpChange = { ip ->
                    hostIp = ip
                    prefs.hostIp = ip
                },
                onLensChange = { lens ->
                    switchLens(lens)
                },
                onResolutionChange = { preset ->
                    resolution = preset
                    prefs.resolutionPreset = preset
                    if (streamState == StreamState.LIVE || streamState == StreamState.CONNECTING) {
                        restartStream()
                    }
                },
                onCodecChange = { nextCodec ->
                    codec = nextCodec
                    prefs.codec = nextCodec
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

    private fun switchLens(nextLens: LensType) {
        if (nextLens == activeLens) return
        activeLens = nextLens
        prefs.lensType = nextLens
        if (streamState == StreamState.LIVE || streamState == StreamState.CONNECTING) {
            restartStream()
        }
    }

    private fun startStream() {
        errorMessage = null
        val candidate = availableLenses[activeLens]
            ?: availableLenses[LensType.REAR_MAIN]
            ?: availableLenses.values.firstOrNull()
        if (candidate == null) {
            errorMessage = "No camera hardware found"
            streamState = StreamState.ERROR
            return
        }
        streamState = StreamState.CONNECTING
        wsClient.connect(prefs.effectiveHost(), prefs.wsPort)
        pipeline.start(
            cameraId = candidate.cameraId,
            preset = resolution,
            codec = codec,
            host = prefs.effectiveHost(),
            port = prefs.streamPort,
            controls = controls,
            localPreviewSurface = if (dimScreen) null else previewSurface
        )
    }

    private fun restartStream() {
        pipeline.stop()
        startStream()
    }

    private fun stopStream() {
        pipeline.stop()
        streamState = StreamState.IDLE
    }

    private fun applyScreenDim(dim: Boolean) {
        val lp = window.attributes
        lp.screenBrightness = if (dim) 0.01f else WindowManager.LayoutParams.BRIGHTNESS_OVERRIDE_NONE
        window.attributes = lp
    }

    override fun onDestroy() {
        super.onDestroy()
        pipeline.stop()
        wsClient.disconnect()
    }
}

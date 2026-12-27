package dev.phonecam.app.ui

import android.graphics.Matrix
import android.graphics.RectF
import android.graphics.SurfaceTexture
import android.os.Build
import android.view.Surface
import android.view.TextureView
import kotlin.math.max
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.slideInVertically
import androidx.compose.animation.slideOutVertically
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxScope
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.systemBarsPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Switch
import androidx.compose.material3.SwitchDefaults
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.blur
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.Shape
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.viewinterop.AndroidView
import dev.phonecam.app.model.DiscoveredHost
import dev.phonecam.app.model.LensCandidate
import dev.phonecam.app.model.LensType
import dev.phonecam.app.model.PhoneTelemetry
import dev.phonecam.app.model.ResolutionPreset
import dev.phonecam.app.model.StreamState
import dev.phonecam.app.model.TransportMode
import dev.phonecam.app.model.VideoCodec

private val Obsidian = Color(0xFF080808)
private val TextPrimary = Color(0xFFF4F4F5)
private val TextMuted = Color(0xFFA1A1AA)
private val PrimaryFill = Color(0xFFF4F4F5)
private val PrimaryFg = Color(0xFF09090B)
private val SemRed = Color(0xFFEF4444)
private val SemAmber = Color(0xFFF59E0B)
private val SemGreen = Color(0xFF22C55E)

private val GlassFillBrush = Brush.linearGradient(
    colors = listOf(
        Color.White.copy(alpha = 0.09f),
        Color.White.copy(alpha = 0.04f),
        Color(0xFF121212).copy(alpha = 0.35f)
    )
)

private val SpecularRimBrush = Brush.linearGradient(
    colors = listOf(
        Color.White.copy(alpha = 0.32f),
        Color.White.copy(alpha = 0.14f),
        Color.White.copy(alpha = 0.08f)
    )
)

@Composable
fun MainScreen(
    streamState: StreamState,
    wsConnected: Boolean,
    errorMessage: String?,
    debugLogs: List<String>,
    discoveredHosts: List<DiscoveredHost>,
    isScanningLan: Boolean,
    vpnActive: Boolean,
    transport: TransportMode,
    hostIp: String,
    activeLens: LensType,
    availableLenses: Map<LensType, LensCandidate>,
    resolution: ResolutionPreset,
    codec: VideoCodec,
    telemetry: PhoneTelemetry,
    dimScreen: Boolean,
    hasCameraPermission: Boolean,
    onPreviewSurfaceChanged: (Surface?) -> Unit,
    onTransportChange: (TransportMode) -> Unit,
    onHostIpChange: (String) -> Unit,
    onSelectDiscoveredHost: (DiscoveredHost) -> Unit,
    onToggleLanScan: () -> Unit,
    onLensChange: (LensType) -> Unit,
    onResolutionChange: (ResolutionPreset) -> Unit,
    onCodecChange: (VideoCodec) -> Unit,
    onDimScreenChange: (Boolean) -> Unit,
    onToggleStream: () -> Unit,
    onRequestPermission: () -> Unit
) {
    val isLive = streamState == StreamState.LIVE || streamState == StreamState.CONNECTING
    var showLogPanel by remember { mutableStateOf(false) }
    var hudVisible by remember { mutableStateOf(true) }

    Box(
        modifier = Modifier
            .fillMaxSize()
            .background(Obsidian)
    ) {
        // Keep TextureView mounted when camera permission is granted so SurfaceTexture is ready
        // before Start Stream is pressed, avoiding Camera2 reopen races.
        if (hasCameraPermission) {
            val activeCandidate = availableLenses[activeLens] ?: availableLenses[LensType.REAR_MAIN]
            LiveCameraPreview(
                bufferWidth = resolution.width,
                bufferHeight = resolution.height,
                sensorOrientation = activeCandidate?.sensorOrientation ?: 90,
                isFrontCamera = activeLens == LensType.FRONT,
                modifier = Modifier.fillMaxSize(),
                onSurfaceChanged = onPreviewSurfaceChanged
            )
        } else {
            DisposableEffect(Unit) {
                onPreviewSurfaceChanged(null)
                onDispose { }
            }
        }

        if (!isLive || dimScreen) {
            Box(
                modifier = Modifier
                    .fillMaxSize()
                    .background(Obsidian)
            )
            ViewfinderIdleBackdrop(
                dimmed = dimScreen,
                lensLabel = activeLens.label,
                modifier = Modifier.fillMaxSize()
            )
        }

        // Tap anywhere on the preview when HUD is hidden to restore controls immediately
        if (!hudVisible) {
            Box(
                modifier = Modifier
                    .fillMaxSize()
                    .clickable(
                        interactionSource = remember { MutableInteractionSource() },
                        indication = null
                    ) { hudVisible = true }
            )
        }

        Column(
            modifier = Modifier
                .fillMaxSize()
                .systemBarsPadding()
                .padding(horizontal = 16.dp, vertical = 14.dp)
                .alpha(if (dimScreen) 0.35f else 1f),
            verticalArrangement = Arrangement.SpaceBetween
        ) {
            // Top floating Liquid Glass telemetry pill + toggleable mini debug log
            AnimatedVisibility(
                visible = hudVisible,
                enter = fadeIn() + slideInVertically { -it / 2 },
                exit = fadeOut() + slideOutVertically { -it / 2 }
            ) {
                Column(
                    modifier = Modifier.fillMaxWidth(),
                    horizontalAlignment = Alignment.CenterHorizontally,
                    verticalArrangement = Arrangement.spacedBy(8.dp)
                ) {
                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically
                    ) {
                        StatusPill(
                            state = streamState,
                            wsConnected = wsConnected,
                            errorMessage = errorMessage,
                            transport = transport,
                            fps = telemetry.actualFps,
                            bitrateMbps = telemetry.actualBitrateMbps,
                            batteryPercent = telemetry.batteryPercent,
                            onHideHud = { hudVisible = false },
                            modifier = Modifier.weight(1f, fill = false)
                        )

                        LiquidGlassContainer(
                            shape = RoundedCornerShape(999.dp),
                            modifier = Modifier
                                .padding(start = 8.dp)
                                .clickable { showLogPanel = !showLogPanel }
                        ) {
                            Text(
                                text = if (showLogPanel) "HIDE" else "LOG",
                                color = TextPrimary,
                                fontFamily = FontFamily.Monospace,
                                fontSize = 10.5.sp,
                                fontWeight = FontWeight.SemiBold,
                                modifier = Modifier.padding(horizontal = 12.dp, vertical = 9.dp)
                            )
                        }
                    }

                    if (showLogPanel) {
                        MiniDebugLogPanel(logs = debugLogs)
                    }
                }
            }

            // Bottom floating Liquid Glass dock
            AnimatedVisibility(
                visible = hudVisible,
                enter = fadeIn() + slideInVertically { it / 2 },
                exit = fadeOut() + slideOutVertically { it / 2 }
            ) {
                Column(
                    modifier = Modifier.fillMaxWidth(),
                    verticalArrangement = Arrangement.spacedBy(10.dp)
                ) {
                if (!hasCameraPermission) {
                    LiquidGlassContainer(
                        shape = RoundedCornerShape(20.dp),
                        modifier = Modifier.fillMaxWidth()
                    ) {
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(horizontal = 16.dp, vertical = 12.dp),
                            horizontalArrangement = Arrangement.SpaceBetween,
                            verticalAlignment = Alignment.CenterVertically
                        ) {
                            Text(
                                text = "Camera permission required",
                                color = TextPrimary,
                                fontSize = 13.sp,
                                fontWeight = FontWeight.Medium
                            )
                            Button(
                                onClick = onRequestPermission,
                                colors = ButtonDefaults.buttonColors(
                                    containerColor = PrimaryFill,
                                    contentColor = PrimaryFg
                                ),
                                shape = RoundedCornerShape(999.dp)
                            ) {
                                Text("Grant", fontSize = 12.sp, fontWeight = FontWeight.SemiBold)
                            }
                        }
                    }
                }

                // Lens, Transport & Format Glass Panel
                LiquidGlassContainer(
                    shape = RoundedCornerShape(20.dp),
                    modifier = Modifier.fillMaxWidth()
                ) {
                    Column(
                        modifier = Modifier.padding(14.dp),
                        verticalArrangement = Arrangement.spacedBy(11.dp)
                    ) {
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.SpaceBetween,
                            verticalAlignment = Alignment.CenterVertically
                        ) {
                            SectionLabel("LENS")
                            Text(
                                text = "${resolution.label} · ${codec.label}",
                                color = TextMuted,
                                fontFamily = FontFamily.Monospace,
                                fontSize = 10.5.sp
                            )
                        }

                        GlassSegmentedTrack {
                            LensType.entries.forEach { lens ->
                                val available = availableLenses.containsKey(lens)
                                SegmentedOption(
                                    label = lens.label,
                                    selected = activeLens == lens,
                                    enabled = available || lens == LensType.REAR_MAIN || lens == LensType.FRONT,
                                    modifier = Modifier.weight(1f),
                                    onClick = { onLensChange(lens) }
                                )
                            }
                        }

                        SectionLabel("TRANSPORT")
                        GlassSegmentedTrack {
                            TransportMode.entries.forEach { mode ->
                                SegmentedOption(
                                    label = mode.label,
                                    selected = transport == mode,
                                    enabled = true,
                                    modifier = Modifier.weight(1f),
                                    onClick = { onTransportChange(mode) }
                                )
                            }
                        }

                        if (transport == TransportMode.WIFI) {
                            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                                Box(
                                    modifier = Modifier
                                        .fillMaxWidth()
                                        .clip(RoundedCornerShape(14.dp))
                                        .background(Color.Black.copy(alpha = 0.28f))
                                        .border(0.75.dp, SpecularRimBrush, RoundedCornerShape(14.dp))
                                        .padding(horizontal = 14.dp, vertical = 10.dp)
                                ) {
                                    Row(
                                        verticalAlignment = Alignment.CenterVertically,
                                        horizontalArrangement = Arrangement.SpaceBetween,
                                        modifier = Modifier.fillMaxWidth()
                                    ) {
                                        Text(
                                            text = "HOST IP",
                                            color = TextMuted,
                                            fontSize = 10.sp,
                                            fontWeight = FontWeight.SemiBold,
                                            letterSpacing = 1.sp
                                        )
                                    BasicTextField(
                                        value = hostIp,
                                        onValueChange = onHostIpChange,
                                        singleLine = true,
                                        keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
                                        textStyle = TextStyle(
                                            color = TextPrimary,
                                            fontFamily = FontFamily.Monospace,
                                            fontSize = 13.sp
                                        ),
                                        cursorBrush = SolidColor(TextPrimary),
                                        modifier = Modifier
                                            .weight(1f)
                                            .padding(start = 12.dp)
                                    )
                                }
                            }

                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                horizontalArrangement = Arrangement.SpaceBetween,
                                verticalAlignment = Alignment.CenterVertically
                            ) {
                                Text(
                                    text = when {
                                        discoveredHosts.isNotEmpty() -> "${discoveredHosts.size} host(s) on LAN"
                                        isScanningLan -> "Scanning UDP :9001…"
                                        else -> "Tap Auto-Detect to find Linux host"
                                    },
                                    color = TextMuted,
                                    fontFamily = FontFamily.Monospace,
                                    fontSize = 10.5.sp
                                )
                                Box(
                                    modifier = Modifier
                                        .clip(RoundedCornerShape(999.dp))
                                        .background(
                                            if (isScanningLan) Color.White.copy(alpha = 0.22f)
                                            else PrimaryFill
                                        )
                                        .border(
                                            0.5.dp,
                                            Color.White.copy(alpha = 0.26f),
                                            RoundedCornerShape(999.dp)
                                        )
                                        .clickable { onToggleLanScan() }
                                        .padding(horizontal = 12.dp, vertical = 6.dp)
                                ) {
                                    Text(
                                        text = if (isScanningLan) "Scanning" else "Auto-Detect",
                                        color = if (isScanningLan) TextPrimary else PrimaryFg,
                                        fontFamily = FontFamily.SansSerif,
                                        fontSize = 11.sp,
                                        fontWeight = FontWeight.SemiBold
                                    )
                                }
                            }

                            if (vpnActive) {
                                Text(
                                    text = "VPN active — LAN may be blocked",
                                    color = SemAmber,
                                    fontFamily = FontFamily.Monospace,
                                    fontSize = 10.5.sp
                                )
                            }

                            if (discoveredHosts.isNotEmpty()) {
                                Column(verticalArrangement = Arrangement.spacedBy(5.dp)) {
                                    discoveredHosts.forEach { host ->
                                        val isSelected = host.ip == hostIp
                                        Row(
                                            modifier = Modifier
                                                .fillMaxWidth()
                                                .clip(RoundedCornerShape(12.dp))
                                                .background(
                                                    if (isSelected) Color.White.copy(alpha = 0.14f)
                                                    else Color.Black.copy(alpha = 0.22f)
                                                )
                                                .border(
                                                    0.5.dp,
                                                    if (isSelected) Color.White.copy(alpha = 0.34f)
                                                    else Color.White.copy(alpha = 0.12f),
                                                    RoundedCornerShape(12.dp)
                                                )
                                                .clickable { onSelectDiscoveredHost(host) }
                                                .padding(horizontal = 12.dp, vertical = 8.dp),
                                            verticalAlignment = Alignment.CenterVertically,
                                            horizontalArrangement = Arrangement.spacedBy(8.dp)
                                        ) {
                                            Box(
                                                modifier = Modifier
                                                    .size(6.dp)
                                                    .clip(CircleShape)
                                                    .background(SemGreen)
                                            )
                                            Text(
                                                text = "${host.host} · ${host.ip}",
                                                color = TextPrimary,
                                                fontFamily = FontFamily.Monospace,
                                                fontSize = 11.sp,
                                                maxLines = 1,
                                                overflow = TextOverflow.Ellipsis
                                            )
                                        }
                                    }
                                }
                            }
                            }
                        } else {
                            Text(
                                text = "USB loopback 127.0.0.1 · adb reverse tcp:9000 & tcp:8090",
                                color = TextMuted,
                                fontFamily = FontFamily.Monospace,
                                fontSize = 10.5.sp
                            )
                        }

                        SectionLabel("FORMAT")
                        Row(
                            modifier = Modifier.fillMaxWidth(),
                            horizontalArrangement = Arrangement.spacedBy(8.dp)
                        ) {
                            GlassSegmentedTrack(modifier = Modifier.weight(1.75f)) {
                                ResolutionPreset.entries.forEach { preset ->
                                    SegmentedOption(
                                        label = preset.label,
                                        selected = resolution == preset,
                                        enabled = true,
                                        modifier = Modifier.weight(1f),
                                        onClick = { onResolutionChange(preset) }
                                    )
                                }
                            }

                            GlassSegmentedTrack(modifier = Modifier.weight(1f)) {
                                VideoCodec.entries.forEach { item ->
                                    SegmentedOption(
                                        label = item.label,
                                        selected = codec == item,
                                        enabled = true,
                                        modifier = Modifier.weight(1f),
                                        onClick = { onCodecChange(item) }
                                    )
                                }
                            }
                        }
                    }
                }

                // Start / Stop + OLED Dim Dock
                LiquidGlassContainer(
                    shape = RoundedCornerShape(20.dp),
                    modifier = Modifier.fillMaxWidth()
                ) {
                    Column(
                        modifier = Modifier.padding(14.dp),
                        verticalArrangement = Arrangement.spacedBy(12.dp)
                    ) {
                        Row(
                            modifier = Modifier
                                .fillMaxWidth()
                                .padding(horizontal = 4.dp),
                            horizontalArrangement = Arrangement.SpaceBetween,
                            verticalAlignment = Alignment.CenterVertically
                        ) {
                            Column {
                                Text(
                                    text = "OLED Dim",
                                    color = TextPrimary,
                                    fontSize = 13.sp,
                                    fontWeight = FontWeight.Medium
                                )
                                Text(
                                    text = if (wsConnected) "WS connected · ${telemetry.thermalStatus}" else "WS offline · ${telemetry.thermalStatus}",
                                    color = TextMuted,
                                    fontFamily = FontFamily.Monospace,
                                    fontSize = 10.5.sp
                                )
                            }
                            Switch(
                                checked = dimScreen,
                                onCheckedChange = onDimScreenChange,
                                colors = SwitchDefaults.colors(
                                    checkedThumbColor = Color.White,
                                    checkedTrackColor = SemGreen,
                                    uncheckedThumbColor = TextPrimary,
                                    uncheckedTrackColor = Color.White.copy(alpha = 0.14f)
                                )
                            )
                        }

                        Button(
                            onClick = onToggleStream,
                            enabled = hasCameraPermission,
                            shape = RoundedCornerShape(999.dp),
                            colors = ButtonDefaults.buttonColors(
                                containerColor = if (isLive) Color.White.copy(alpha = 0.10f) else PrimaryFill,
                                contentColor = if (isLive) TextPrimary else PrimaryFg
                            ),
                            modifier = Modifier
                                .fillMaxWidth()
                                .height(54.dp)
                                .then(
                                    if (isLive) {
                                        Modifier.border(0.75.dp, SpecularRimBrush, RoundedCornerShape(999.dp))
                                    } else {
                                        Modifier
                                    }
                                )
                        ) {
                            Row(
                                verticalAlignment = Alignment.CenterVertically,
                                horizontalArrangement = Arrangement.spacedBy(10.dp)
                            ) {
                                if (isLive) {
                                    Box(
                                        modifier = Modifier
                                            .size(8.dp)
                                            .clip(CircleShape)
                                            .background(SemRed)
                                    )
                                }
                                Text(
                                    text = if (isLive) "Stop" else "Start Stream",
                                    fontSize = 15.sp,
                                    fontWeight = FontWeight.SemiBold
                                )
                            }
                        }
                    }
                }
            }
        }
        }

        AnimatedVisibility(
            visible = !hudVisible,
            enter = fadeIn(),
            exit = fadeOut(),
            modifier = Modifier
                .align(Alignment.BottomEnd)
                .navigationBarsPadding()
                .padding(end = 16.dp, bottom = 16.dp)
        ) {
            LiquidGlassContainer(
                shape = RoundedCornerShape(999.dp),
                modifier = Modifier
                    .alpha(0.70f)
                    .clickable(onClick = { hudVisible = true })
            ) {
                Row(
                    modifier = Modifier.padding(horizontal = 12.dp, vertical = 7.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(6.dp)
                ) {
                    if (isLive) {
                        Box(
                            modifier = Modifier
                                .size(6.dp)
                                .clip(CircleShape)
                                .background(SemRed)
                        )
                    }
                    Text(
                        text = "Show HUD",
                        color = TextPrimary.copy(alpha = 0.80f),
                        fontSize = 11.sp,
                        fontFamily = FontFamily.Monospace
                    )
                }
            }
        }
    }
}

@Composable
private fun MiniDebugLogPanel(logs: List<String>) {
    val scroll = rememberScrollState()
    LiquidGlassContainer(
        shape = RoundedCornerShape(16.dp),
        modifier = Modifier.fillMaxWidth()
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .heightIn(min = 52.dp, max = 140.dp)
                .verticalScroll(scroll)
                .padding(horizontal = 12.dp, vertical = 10.dp),
            verticalArrangement = Arrangement.spacedBy(4.dp)
        ) {
            if (logs.isEmpty()) {
                Text(
                    text = "No events yet",
                    color = TextMuted,
                    fontFamily = FontFamily.Monospace,
                    fontSize = 10.5.sp
                )
            } else {
                logs.forEach { line ->
                    Text(
                        text = line,
                        color = if (line.contains("ERR:", ignoreCase = true)) SemAmber else TextPrimary,
                        fontFamily = FontFamily.Monospace,
                        fontSize = 10.5.sp
                    )
                }
            }
        }
    }
}

@Composable
private fun LiquidGlassContainer(
    shape: Shape,
    modifier: Modifier = Modifier,
    content: @Composable BoxScope.() -> Unit
) {
    val blurMod = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
        Modifier.blur(18.dp)
    } else {
        Modifier
    }

    Box(
        modifier = modifier
            .clip(shape)
            .border(width = 0.75.dp, brush = SpecularRimBrush, shape = shape)
    ) {
        Box(
            modifier = Modifier
                .matchParentSize()
                .then(blurMod)
                .background(GlassFillBrush)
        )
        content()
    }
}

@Composable
private fun GlassSegmentedTrack(
    modifier: Modifier = Modifier,
    content: @Composable androidx.compose.foundation.layout.RowScope.() -> Unit
) {
    Row(
        modifier = modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(999.dp))
            .background(Color.Black.copy(alpha = 0.25f))
            .border(0.5.dp, Color.White.copy(alpha = 0.12f), RoundedCornerShape(999.dp))
            .padding(3.dp),
        horizontalArrangement = Arrangement.spacedBy(3.dp),
        content = content
    )
}

@Composable
private fun LiveCameraPreview(
    bufferWidth: Int,
    bufferHeight: Int,
    sensorOrientation: Int,
    isFrontCamera: Boolean,
    modifier: Modifier = Modifier,
    onSurfaceChanged: (Surface?) -> Unit
) {
    val activeSurfaceHolder = remember { arrayOfNulls<Surface>(1) }

    DisposableEffect(Unit) {
        onDispose {
            runCatching { activeSurfaceHolder[0]?.release() }
            activeSurfaceHolder[0] = null
            onSurfaceChanged(null)
        }
    }

    AndroidView(
        modifier = modifier,
        update = { tv ->
            runCatching {
                tv.surfaceTexture?.setDefaultBufferSize(bufferWidth, bufferHeight)
                if (tv.width > 0 && tv.height > 0) {
                    configureTransform(
                        textureView = tv,
                        viewWidth = tv.width,
                        viewHeight = tv.height,
                        bufferWidth = bufferWidth,
                        bufferHeight = bufferHeight,
                        sensorOrientation = sensorOrientation,
                        isFrontCamera = isFrontCamera
                    )
                }
            }
        },
        factory = { context ->
            TextureView(context).apply {
                surfaceTextureListener = object : TextureView.SurfaceTextureListener {
                    override fun onSurfaceTextureAvailable(st: SurfaceTexture, w: Int, h: Int) {
                        runCatching {
                            st.setDefaultBufferSize(bufferWidth, bufferHeight)
                            configureTransform(
                                textureView = this@apply,
                                viewWidth = w,
                                viewHeight = h,
                                bufferWidth = bufferWidth,
                                bufferHeight = bufferHeight,
                                sensorOrientation = sensorOrientation,
                                isFrontCamera = isFrontCamera
                            )
                            val s = Surface(st)
                            activeSurfaceHolder[0] = s
                            onSurfaceChanged(s)
                        }.onFailure {
                            onSurfaceChanged(null)
                        }
                    }

                    override fun onSurfaceTextureSizeChanged(st: SurfaceTexture, w: Int, h: Int) {
                        runCatching {
                            configureTransform(
                                textureView = this@apply,
                                viewWidth = w,
                                viewHeight = h,
                                bufferWidth = bufferWidth,
                                bufferHeight = bufferHeight,
                                sensorOrientation = sensorOrientation,
                                isFrontCamera = isFrontCamera
                            )
                        }
                    }

                    override fun onSurfaceTextureDestroyed(st: SurfaceTexture): Boolean {
                        runCatching { activeSurfaceHolder[0]?.release() }
                        activeSurfaceHolder[0] = null
                        onSurfaceChanged(null)
                        return true
                    }

                    override fun onSurfaceTextureUpdated(st: SurfaceTexture) {}
                }
            }
        }
    )
}

private fun configureTransform(
    textureView: TextureView,
    viewWidth: Int,
    viewHeight: Int,
    bufferWidth: Int,
    bufferHeight: Int,
    sensorOrientation: Int,
    isFrontCamera: Boolean
) {
    if (viewWidth <= 0 || viewHeight <= 0 || bufferWidth <= 0 || bufferHeight <= 0) return

    val rotation = textureView.display?.rotation ?: Surface.ROTATION_0
    val matrix = Matrix()
    val centerX = viewWidth / 2f
    val centerY = viewHeight / 2f

    // Determine effective upright content dimensions after Android's sensor-to-natural rotation
    val swapped = (sensorOrientation == 90 || sensorOrientation == 270)
    val displayLandscape = (rotation == Surface.ROTATION_90 || rotation == Surface.ROTATION_270)

    if (displayLandscape) {
        val viewRect = RectF(0f, 0f, viewWidth.toFloat(), viewHeight.toFloat())
        val bufferRect = RectF(0f, 0f, bufferHeight.toFloat(), bufferWidth.toFloat())
        bufferRect.offset(centerX - bufferRect.centerX(), centerY - bufferRect.centerY())
        matrix.setRectToRect(viewRect, bufferRect, Matrix.ScaleToFit.FILL)

        val scale = max(
            viewHeight.toFloat() / bufferHeight.toFloat(),
            viewWidth.toFloat() / bufferWidth.toFloat()
        )
        matrix.postScale(scale, scale, centerX, centerY)
        matrix.postRotate((90 * (rotation - 2)).toFloat(), centerX, centerY)
    } else {
        // Portrait (ROTATION_0 or ROTATION_180): TextureView already rotates the Camera2 buffer
        // upright by sensorOrientation, but stretches (contentW x contentH) to (viewW x viewH).
        // Undo the non-uniform stretch and apply uniform center-crop scaling.
        val contentW = (if (swapped) bufferHeight else bufferWidth).toFloat()
        val contentH = (if (swapped) bufferWidth else bufferHeight).toFloat()
        val coverScale = max(viewWidth / contentW, viewHeight / contentH)
        val sx = (contentW * coverScale) / viewWidth.toFloat()
        val sy = (contentH * coverScale) / viewHeight.toFloat()
        matrix.setScale(sx, sy, centerX, centerY)

        if (rotation == Surface.ROTATION_180) {
            matrix.postRotate(180f, centerX, centerY)
        }
    }

    if (isFrontCamera) {
        matrix.postScale(-1f, 1f, centerX, centerY)
    }

    textureView.setTransform(matrix)
}

@Composable
private fun ViewfinderIdleBackdrop(
    dimmed: Boolean,
    lensLabel: String,
    modifier: Modifier = Modifier
) {
    Box(
        modifier = modifier.padding(top = 80.dp, bottom = 320.dp),
        contentAlignment = Alignment.Center
    ) {
        Text(
            text = if (dimmed) "OLED DIM · $lensLabel" else "STANDBY · $lensLabel",
            color = Color.White.copy(alpha = 0.22f),
            fontFamily = FontFamily.Monospace,
            fontSize = 11.sp,
            letterSpacing = 1.6.sp
        )
    }
}

@Composable
private fun StatusPill(
    state: StreamState,
    wsConnected: Boolean,
    errorMessage: String?,
    transport: TransportMode,
    fps: Float,
    bitrateMbps: Float,
    batteryPercent: Int,
    onHideHud: () -> Unit,
    modifier: Modifier = Modifier
) {
    val dotColor = when {
        state == StreamState.LIVE -> SemRed
        state == StreamState.CONNECTING -> SemAmber
        !errorMessage.isNullOrBlank() || state == StreamState.ERROR -> SemAmber
        wsConnected -> SemGreen
        else -> TextMuted
    }

    LiquidGlassContainer(shape = RoundedCornerShape(999.dp), modifier = modifier) {
        Row(
            modifier = Modifier.padding(start = 14.dp, end = 10.dp, top = 9.dp, bottom = 9.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp)
        ) {
            Box(
                modifier = Modifier
                    .size(7.dp)
                    .clip(CircleShape)
                    .background(dotColor)
            )
            if (!errorMessage.isNullOrBlank()) {
                Text(
                    text = errorMessage,
                    color = SemAmber,
                    fontFamily = FontFamily.Monospace,
                    fontSize = 10.5.sp,
                    fontWeight = FontWeight.SemiBold,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f, fill = false)
                )
                PillSep()
                PillText(transport.label)
                PillSep()
                PillText("$batteryPercent%")
            } else {
                PillText(state.label, bold = true)
                PillSep()
                PillText(transport.label)
                PillSep()
                PillText("${fps.toInt()}fps")
                PillSep()
                PillText("%.1fM".format(bitrateMbps))
                PillSep()
                PillText("$batteryPercent%")
            }
            PillSep()
            HideHudIconButton(onClick = onHideHud)
        }
    }
}

@Composable
private fun HideHudIconButton(onClick: () -> Unit) {
    Box(
        modifier = Modifier
            .size(22.dp)
            .clip(CircleShape)
            .background(Color.White.copy(alpha = 0.08f))
            .clickable(onClick = onClick),
        contentAlignment = Alignment.Center
    ) {
        Canvas(modifier = Modifier.size(13.dp)) {
            val w = size.width
            val h = size.height
            val eyePath = Path().apply {
                moveTo(0.8f, h / 2f)
                cubicTo(w * 0.28f, h * 0.14f, w * 0.72f, h * 0.14f, w - 0.8f, h / 2f)
                cubicTo(w * 0.72f, h * 0.86f, w * 0.28f, h * 0.86f, 0.8f, h / 2f)
            }
            drawPath(eyePath, color = TextPrimary, style = Stroke(width = 1.3f, cap = StrokeCap.Round))
            drawCircle(color = TextPrimary, radius = w * 0.13f, center = Offset(w / 2f, h / 2f))
            drawLine(
                color = TextPrimary,
                start = Offset(w * 0.15f, h * 0.85f),
                end = Offset(w * 0.85f, h * 0.15f),
                strokeWidth = 1.4f,
                cap = StrokeCap.Round
            )
        }
    }
}

@Composable
private fun PillText(text: String, bold: Boolean = false) {
    Text(
        text = text,
        color = TextPrimary,
        fontFamily = FontFamily.Monospace,
        fontSize = 11.sp,
        fontWeight = if (bold) FontWeight.Bold else FontWeight.Normal
    )
}

@Composable
private fun PillSep() {
    Box(
        modifier = Modifier
            .size(width = 1.dp, height = 11.dp)
            .background(Color.White.copy(alpha = 0.16f))
    )
}

@Composable
private fun SectionLabel(text: String) {
    Text(
        text = text,
        color = TextMuted,
        fontSize = 10.sp,
        fontWeight = FontWeight.SemiBold,
        letterSpacing = 1.1.sp
    )
}

@Composable
private fun SegmentedOption(
    label: String,
    selected: Boolean,
    enabled: Boolean,
    modifier: Modifier = Modifier,
    onClick: () -> Unit
) {
    Box(
        modifier = modifier
            .height(32.dp)
            .clip(RoundedCornerShape(999.dp))
            .background(if (selected) Color.White.copy(alpha = 0.18f) else Color.Transparent)
            .then(
                if (selected) {
                    Modifier.border(0.5.dp, Color.White.copy(alpha = 0.25f), RoundedCornerShape(999.dp))
                } else {
                    Modifier
                }
            )
            .clickable(enabled = enabled, onClick = onClick),
        contentAlignment = Alignment.Center
    ) {
        Text(
            text = label,
            color = when {
                !enabled -> Color.White.copy(alpha = 0.28f)
                selected -> TextPrimary
                else -> TextMuted
            },
            fontSize = 12.sp,
            fontWeight = if (selected) FontWeight.SemiBold else FontWeight.Medium
        )
    }
}

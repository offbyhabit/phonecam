package dev.phonecam.app.camera

import android.Manifest
import android.annotation.SuppressLint
import android.content.Context
import android.content.pm.PackageManager
import android.graphics.Rect
import android.hardware.camera2.CameraAccessException
import android.hardware.camera2.CameraCaptureSession
import android.hardware.camera2.CameraCharacteristics
import android.hardware.camera2.CameraDevice
import android.hardware.camera2.CameraManager
import android.hardware.camera2.CameraMetadata
import android.hardware.camera2.CaptureRequest
import android.hardware.camera2.params.RggbChannelVector
import android.media.MediaCodec
import android.media.MediaCodecInfo
import android.media.MediaFormat
import android.os.Build
import android.os.Handler
import android.os.HandlerThread
import android.util.Range
import android.view.Surface
import androidx.core.content.ContextCompat
import dev.phonecam.app.model.CameraControls
import dev.phonecam.app.model.ResolutionPreset
import dev.phonecam.app.model.VideoCodec
import dev.phonecam.app.network.TcpStreamClient
import java.nio.ByteBuffer
import kotlin.math.roundToInt

class VideoStreamPipeline(
    private val context: Context,
    private val cameraManager: CameraManager,
    private val onStats: (fps: Float, bitrateMbps: Float) -> Unit,
    private val onLog: (String) -> Unit,
    private val onError: (String) -> Unit
) {
    private data class EncoderSpec(
        val width: Int,
        val height: Int,
        val fps: Int,
        val bitrateBps: Int,
        val codec: VideoCodec,
        val includeBitrateMode: Boolean
    )

    private val stateLock = Any()

    private var cameraThread: HandlerThread? = null
    private var cameraHandler: Handler? = null

    private var cameraDevice: CameraDevice? = null
    private var captureSession: CameraCaptureSession? = null
    private var characteristics: CameraCharacteristics? = null
    private var previewSurface: Surface? = null

    private var mediaCodec: MediaCodec? = null
    private var encoderSurface: Surface? = null
    private var tcpClient: TcpStreamClient? = null
    private var codecConfigBytes: ByteArray? = null

    @Volatile
    private var isStreaming = false
    @Volatile
    private var isClosed = true
    @Volatile
    private var isSessionActive = false

    private var currentControls = CameraControls()
    private var activeCodec = VideoCodec.H264
    private var activeFps = 30

    private var windowStartNs = System.nanoTime()
    private var framesInWindow = 0
    private var bytesInWindow = 0L

    @SuppressLint("MissingPermission")
    fun start(
        cameraId: String,
        preset: ResolutionPreset,
        codec: VideoCodec,
        host: String,
        port: Int,
        controls: CameraControls,
        localPreviewSurface: Surface? = null
    ) {
        if (ContextCompat.checkSelfPermission(context, Manifest.permission.CAMERA) != PackageManager.PERMISSION_GRANTED) {
            onLog("ERR: CAMERA permission not granted")
            onError("ERR: camera denied")
            return
        }

        stop()

        synchronized(stateLock) {
            currentControls = controls
            previewSurface = localPreviewSurface
            isClosed = false
            isStreaming = true
        }

        val thread = HandlerThread("PhoneCam-Camera2").apply { start() }
        cameraThread = thread
        val handler = Handler(thread.looper)
        cameraHandler = handler

        try {
            characteristics = cameraManager.getCameraCharacteristics(cameraId)
        } catch (t: Throwable) {
            onLog("ERR: camera chars: ${t.message}")
            onError("ERR: ${t.message?.take(28) ?: "camera unavailable"}")
            stop()
            return
        }

        val sender = TcpStreamClient(
            host = host,
            port = port,
            onConnected = {
                onLog("TCP link ready ($host:$port)")
            },
            onLog = onLog,
            onError = { err ->
                onError(err)
            }
        ).also { it.start() }
        tcpClient = sender

        val (configured, lastCodecError) = configureEncoderWithFallback(preset, codec, handler, sender)
        if (configured == null) {
            onError("ERR: ${lastCodecError?.take(32) ?: "encoder failed"}")
            stop()
            return
        }

        val (encoder, inputSurface, chosenSpec) = configured
        synchronized(stateLock) {
            if (isClosed) {
                runCatching { encoder.release() }
                runCatching { inputSurface.release() }
                return
            }
            mediaCodec = encoder
            encoderSurface = inputSurface
            activeCodec = chosenSpec.codec
            activeFps = chosenSpec.fps
            windowStartNs = System.nanoTime()
            framesInWindow = 0
            bytesInWindow = 0L
        }

        try {
            onLog("Opening camera $cameraId (${chosenSpec.width}x${chosenSpec.height}@${chosenSpec.fps})")
            cameraManager.openCamera(cameraId, object : CameraDevice.StateCallback() {
                override fun onOpened(device: CameraDevice) {
                    synchronized(stateLock) {
                        if (isClosed || !isStreaming) {
                            runCatching { device.close() }
                            return
                        }
                        cameraDevice = device
                    }
                    onLog("Camera $cameraId opened")
                    createSession(device, inputSurface, chosenSpec.fps, handler)
                }

                override fun onDisconnected(device: CameraDevice) {
                    onLog("Camera $cameraId disconnected")
                    synchronized(stateLock) {
                        if (cameraDevice === device) cameraDevice = null
                    }
                    runCatching { device.close() }
                    if (!isClosed) onError("ERR: camera disconnected")
                }

                override fun onError(device: CameraDevice, error: Int) {
                    onLog("Camera2 error code=$error")
                    synchronized(stateLock) {
                        if (cameraDevice === device) cameraDevice = null
                    }
                    runCatching { device.close() }
                    if (!isClosed) this@VideoStreamPipeline.onError("ERR: camera error $error")
                }
            }, handler)
        } catch (se: SecurityException) {
            onLog("ERR: camera permission denied (${se.message})")
            onError("ERR: camera denied")
            stop()
        } catch (t: Throwable) {
            onLog("ERR: openCamera: ${t.javaClass.simpleName}: ${t.message}")
            onError("ERR: ${t.message?.take(28) ?: "open camera failed"}")
            stop()
        }
    }

    private fun configureEncoderWithFallback(
        preset: ResolutionPreset,
        codec: VideoCodec,
        handler: Handler,
        sender: TcpStreamClient
    ): Pair<Triple<MediaCodec, Surface, EncoderSpec>?, String?> {
        val candidates = listOf(
            EncoderSpec(preset.width, preset.height, preset.fps, preset.bitrateBps, codec, true),
            EncoderSpec(1920, 1080, 30, 5_000_000, VideoCodec.H264, false),
            EncoderSpec(1280, 720, 30, 3_000_000, VideoCodec.H264, false)
        )

        var lastError: String? = null
        for (spec in candidates) {
            var encoder: MediaCodec? = null
            var inputSurface: Surface? = null
            try {
                val format = MediaFormat.createVideoFormat(spec.codec.mimeType, spec.width, spec.height).apply {
                    setInteger(MediaFormat.KEY_COLOR_FORMAT, MediaCodecInfo.CodecCapabilities.COLOR_FormatSurface)
                    setInteger(MediaFormat.KEY_BIT_RATE, spec.bitrateBps)
                    setInteger(MediaFormat.KEY_FRAME_RATE, spec.fps)
                    setInteger(MediaFormat.KEY_I_FRAME_INTERVAL, 1)
                    if (spec.includeBitrateMode) {
                        setInteger(MediaFormat.KEY_BITRATE_MODE, MediaCodecInfo.EncoderCapabilities.BITRATE_MODE_CBR)
                        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                            setInteger(MediaFormat.KEY_LATENCY, 0)
                        }
                    }
                }

                encoder = MediaCodec.createEncoderByType(spec.codec.mimeType)
                encoder.setCallback(object : MediaCodec.Callback() {
                    override fun onInputBufferAvailable(mc: MediaCodec, index: Int) {}

                    override fun onOutputBufferAvailable(mc: MediaCodec, index: Int, info: MediaCodec.BufferInfo) {
                        if (isClosed || !isStreaming) return
                        try {
                            val buf = mc.getOutputBuffer(index)
                            if (buf != null && info.size > 0) {
                                buf.position(info.offset)
                                buf.limit(info.offset + info.size)

                                val codecFlag = if (activeCodec == VideoCodec.H265) TcpStreamClient.FLAG_HEVC else 0
                                val isConfig = (info.flags and MediaCodec.BUFFER_FLAG_CODEC_CONFIG) != 0
                                val isKey = (info.flags and MediaCodec.BUFFER_FLAG_KEY_FRAME) != 0

                                if (isConfig) {
                                    val cfg = ByteArray(info.size)
                                    buf.get(cfg)
                                    codecConfigBytes = cfg
                                    sender.send(ByteBuffer.wrap(cfg), cfg.size, TcpStreamClient.FLAG_CONFIG or codecFlag)
                                } else {
                                    if (isKey) {
                                        codecConfigBytes?.let { cfg ->
                                            sender.send(ByteBuffer.wrap(cfg), cfg.size, TcpStreamClient.FLAG_CONFIG or codecFlag)
                                        }
                                    }
                                    var flags = codecFlag
                                    if (isKey) flags = flags or TcpStreamClient.FLAG_KEYFRAME
                                    sender.send(buf, info.size, flags)
                                    recordFrameStats(info.size)
                                }
                            }
                        } catch (t: Throwable) {
                            onLog("Encoder output error: ${t.message}")
                        } finally {
                            runCatching { mc.releaseOutputBuffer(index, false) }
                        }
                    }

                    override fun onError(mc: MediaCodec, e: MediaCodec.CodecException) {
                        onLog("MediaCodec async error: ${e.message}")
                        if (!isClosed) this@VideoStreamPipeline.onError("ERR: ${e.message?.take(26) ?: "codec error"}")
                    }

                    override fun onOutputFormatChanged(mc: MediaCodec, format: MediaFormat) {
                        onLog("Encoder active: ${spec.codec.label} ${spec.width}x${spec.height}@${spec.fps}")
                    }
                }, handler)

                encoder.configure(format, null, null, MediaCodec.CONFIGURE_FLAG_ENCODE)
                inputSurface = encoder.createInputSurface()
                encoder.start()
                onLog("MediaCodec configured ${spec.codec.label} ${spec.width}x${spec.height}@${spec.fps}")
                return Triple(encoder, inputSurface, spec) to null
            } catch (t: Throwable) {
                lastError = "${t.javaClass.simpleName}: ${t.message}"
                onLog("Codec fallback from ${spec.width}x${spec.height}@${spec.fps}: $lastError")
                runCatching { inputSurface?.release() }
                runCatching { encoder?.release() }
            }
        }
        return null to lastError
    }

    private fun createSession(
        device: CameraDevice,
        encodeSurface: Surface,
        fps: Int,
        handler: Handler,
        includePreview: Boolean = true
    ) {
        if (isClosed || !isStreaming) return
        val validPreview = if (includePreview) previewSurface?.takeIf { it.isValid } else null
        val targets = buildList {
            add(encodeSurface)
            if (validPreview != null) add(validPreview)
        }
        try {
            @Suppress("DEPRECATION")
            device.createCaptureSession(targets, object : CameraCaptureSession.StateCallback() {
                override fun onConfigured(session: CameraCaptureSession) {
                    synchronized(stateLock) {
                        if (isClosed || !isStreaming || cameraDevice !== device) {
                            runCatching { session.close() }
                            return
                        }
                        captureSession = session
                        isSessionActive = true
                    }
                    onLog("CaptureSession configured (${targets.size} surfaces)")
                    applyRepeatingRequest(fps, includePreview = validPreview != null)
                }

                override fun onClosed(session: CameraCaptureSession) {
                    synchronized(stateLock) {
                        if (captureSession === session) {
                            isSessionActive = false
                            captureSession = null
                        }
                    }
                }

                override fun onConfigureFailed(session: CameraCaptureSession) {
                    synchronized(stateLock) {
                        isSessionActive = false
                        if (captureSession === session) captureSession = null
                    }
                    if (isClosed) return
                    if (validPreview != null) {
                        onLog("Session with preview rejected; retrying encoder-only")
                        previewSurface = null
                        createSession(device, encodeSurface, fps, handler, includePreview = false)
                    } else {
                        onLog("CaptureSession configure failed")
                        onError("ERR: camera session failed")
                    }
                }
            }, handler)
        } catch (t: Throwable) {
            if (validPreview != null && !isClosed) {
                onLog("Preview surface error (${t.message}); retrying encoder-only")
                previewSurface = null
                createSession(device, encodeSurface, fps, handler, includePreview = false)
            } else if (!isClosed) {
                onLog("createCaptureSession exception: ${t.message}")
                onError("ERR: ${t.message?.take(28) ?: "session failed"}")
            }
        }
    }

    fun updateControls(controls: CameraControls, targetFps: Int = activeFps) {
        synchronized(stateLock) {
            currentControls = controls
            if (isClosed || !isStreaming || !isSessionActive || cameraDevice == null || captureSession == null) {
                return
            }
        }
        cameraHandler?.post {
            applyRepeatingRequest(targetFps, includePreview = previewSurface?.isValid == true)
        }
    }

    private fun applyRepeatingRequest(targetFps: Int, includePreview: Boolean) {
        synchronized(stateLock) {
            if (isClosed || !isStreaming || !isSessionActive) return
            val device = cameraDevice ?: return
            val session = captureSession ?: return
            val encSurface = encoderSurface ?: return
            val chars = characteristics ?: return

            try {
                val builder = device.createCaptureRequest(CameraDevice.TEMPLATE_RECORD).apply {
                    addTarget(encSurface)
                    if (includePreview) {
                        previewSurface?.takeIf { it.isValid }?.let { addTarget(it) }
                    }

                    set(CaptureRequest.CONTROL_MODE, CameraMetadata.CONTROL_MODE_AUTO)
                    set(CaptureRequest.CONTROL_AE_TARGET_FPS_RANGE, Range(minOf(30, targetFps), targetFps))

                    if (currentControls.iso != null || currentControls.shutterSpeedNs != null) {
                        set(CaptureRequest.CONTROL_AE_MODE, CameraMetadata.CONTROL_AE_MODE_OFF)
                        currentControls.iso?.let { iso ->
                            val isoRange = chars.get(CameraCharacteristics.SENSOR_INFO_SENSITIVITY_RANGE)
                            set(CaptureRequest.SENSOR_SENSITIVITY, isoRange?.clamp(iso) ?: iso)
                        }
                        currentControls.shutterSpeedNs?.let { ns ->
                            val expRange = chars.get(CameraCharacteristics.SENSOR_INFO_EXPOSURE_TIME_RANGE)
                            set(CaptureRequest.SENSOR_EXPOSURE_TIME, expRange?.clamp(ns) ?: ns)
                        }
                    } else {
                        set(CaptureRequest.CONTROL_AE_MODE, CameraMetadata.CONTROL_AE_MODE_ON)
                        val compRange = chars.get(CameraCharacteristics.CONTROL_AE_COMPENSATION_RANGE)
                        if (compRange != null && compRange.upper > compRange.lower) {
                            val comp = (currentControls.exposureNormalized.coerceIn(-1f, 1f) * compRange.upper).roundToInt()
                            set(CaptureRequest.CONTROL_AE_EXPOSURE_COMPENSATION, compRange.clamp(comp))
                        }
                    }

                    if (currentControls.autoWhiteBalance) {
                        set(CaptureRequest.CONTROL_AWB_MODE, CameraMetadata.CONTROL_AWB_MODE_AUTO)
                    } else {
                        set(CaptureRequest.CONTROL_AWB_MODE, CameraMetadata.CONTROL_AWB_MODE_OFF)
                        set(CaptureRequest.COLOR_CORRECTION_MODE, CameraMetadata.COLOR_CORRECTION_MODE_TRANSFORM_MATRIX)
                        set(CaptureRequest.COLOR_CORRECTION_GAINS, kelvinToRggbGains(currentControls.whiteBalanceKelvin))
                    }

                    val zoom = currentControls.zoom.coerceAtLeast(1.0f)
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                        val zoomRange = chars.get(CameraCharacteristics.CONTROL_ZOOM_RATIO_RANGE)
                        set(CaptureRequest.CONTROL_ZOOM_RATIO, zoomRange?.clamp(zoom) ?: zoom)
                    } else {
                        val activeArray = chars.get(CameraCharacteristics.SENSOR_INFO_ACTIVE_ARRAY_SIZE)
                        if (activeArray != null && zoom > 1.01f) {
                            val cw = (activeArray.width() / zoom).toInt()
                            val ch = (activeArray.height() / zoom).toInt()
                            val cx = activeArray.centerX()
                            val cy = activeArray.centerY()
                            set(CaptureRequest.SCALER_CROP_REGION, Rect(cx - cw / 2, cy - ch / 2, cx + cw / 2, cy + ch / 2))
                        }
                    }

                    if (currentControls.autoFocus) {
                        set(CaptureRequest.CONTROL_AF_MODE, CameraMetadata.CONTROL_AF_MODE_CONTINUOUS_VIDEO)
                    } else {
                        set(CaptureRequest.CONTROL_AF_MODE, CameraMetadata.CONTROL_AF_MODE_OFF)
                        val minDist = chars.get(CameraCharacteristics.LENS_INFO_MINIMUM_FOCUS_DISTANCE) ?: 0f
                        set(CaptureRequest.LENS_FOCUS_DISTANCE, currentControls.focusDistance.coerceIn(0f, minDist))
                    }

                    set(
                        CaptureRequest.FLASH_MODE,
                        if (currentControls.torchEnabled) CameraMetadata.FLASH_MODE_TORCH else CameraMetadata.FLASH_MODE_OFF
                    )
                }
                session.setRepeatingRequest(builder.build(), null, cameraHandler)
            } catch (_: IllegalStateException) {
                // CameraDevice or CaptureSession already closed during stop/lens switch; ignore cleanly.
            } catch (e: CameraAccessException) {
                onLog("Repeating request CameraAccess: ${e.message}")
            } catch (t: Throwable) {
                onLog("Repeating request error: ${t.message}")
            }
        }
    }

    private fun recordFrameStats(bytes: Int) {
        framesInWindow++
        bytesInWindow += bytes
        val now = System.nanoTime()
        val elapsedSec = (now - windowStartNs) / 1_000_000_000.0
        if (elapsedSec >= 1.0) {
            val fps = (framesInWindow / elapsedSec).toFloat()
            val mbps = ((bytesInWindow * 8.0) / elapsedSec / 1_000_000.0).toFloat()
            onStats(fps, mbps)
            windowStartNs = now
            framesInWindow = 0
            bytesInWindow = 0L
        }
    }

    fun stop() {
        val oldSession: CameraCaptureSession?
        val oldDevice: CameraDevice?
        val oldCodec: MediaCodec?
        val oldSurface: Surface?
        val oldTcp: TcpStreamClient?
        val oldThread: HandlerThread?

        synchronized(stateLock) {
            isClosed = true
            isStreaming = false
            isSessionActive = false
            oldSession = captureSession
            oldDevice = cameraDevice
            oldCodec = mediaCodec
            oldSurface = encoderSurface
            oldTcp = tcpClient
            oldThread = cameraThread

            captureSession = null
            cameraDevice = null
            mediaCodec = null
            encoderSurface = null
            tcpClient = null
            cameraThread = null
            cameraHandler = null
            codecConfigBytes = null
        }

        runCatching { oldSession?.stopRepeating() }
        runCatching { oldSession?.close() }
        runCatching { oldDevice?.close() }
        runCatching { oldCodec?.stop() }
        runCatching { oldCodec?.release() }
        runCatching { oldSurface?.release() }
        runCatching { oldTcp?.destroy() }
        runCatching { oldThread?.quitSafely() }
        onStats(0f, 0f)
    }

    private fun kelvinToRggbGains(kelvin: Int): RggbChannelVector {
        val shift = (kelvin.coerceIn(2500, 8500) - 5600) / 3000f
        val red = (1.6f + shift * 0.55f).coerceIn(0.9f, 2.5f)
        val blue = (1.6f - shift * 0.55f).coerceIn(0.9f, 2.5f)
        return RggbChannelVector(red, 1.0f, 1.0f, blue)
    }
}

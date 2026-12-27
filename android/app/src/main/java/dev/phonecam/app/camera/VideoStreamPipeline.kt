package dev.phonecam.app.camera

import android.annotation.SuppressLint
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
import dev.phonecam.app.model.CameraControls
import dev.phonecam.app.model.ResolutionPreset
import dev.phonecam.app.model.VideoCodec
import dev.phonecam.app.network.TcpStreamClient
import java.nio.ByteBuffer
import kotlin.math.roundToInt

class VideoStreamPipeline(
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
        stop()
        currentControls = controls
        previewSurface = localPreviewSurface

        val thread = HandlerThread("PhoneCam-Camera2").apply { start() }
        cameraThread = thread
        val handler = Handler(thread.looper)
        cameraHandler = handler

        try {
            characteristics = cameraManager.getCameraCharacteristics(cameraId)
        } catch (e: Exception) {
            onLog("Camera2 characteristics failed: ${e.message}")
            onError("ERR: camera unavailable")
            stop()
            return
        }

        val sender = TcpStreamClient(
            host = host,
            port = port,
            onConnected = {
                onLog("Stream link ready")
            },
            onLog = onLog,
            onError = { err ->
                onError(err)
            }
        ).also { it.start() }
        tcpClient = sender

        val configured = configureEncoderWithFallback(preset, codec, handler, sender)
        if (configured == null) {
            onError("ERR: encoder config failed")
            stop()
            return
        }

        val (encoder, inputSurface, chosenSpec) = configured
        mediaCodec = encoder
        encoderSurface = inputSurface
        activeCodec = chosenSpec.codec
        activeFps = chosenSpec.fps
        isStreaming = true
        windowStartNs = System.nanoTime()
        framesInWindow = 0
        bytesInWindow = 0L

        try {
            onLog("Opening camera $cameraId (${chosenSpec.width}x${chosenSpec.height}@${chosenSpec.fps})")
            cameraManager.openCamera(cameraId, object : CameraDevice.StateCallback() {
                override fun onOpened(device: CameraDevice) {
                    if (!isStreaming) {
                        runCatching { device.close() }
                        return
                    }
                    cameraDevice = device
                    onLog("Camera $cameraId opened")
                    createSession(device, inputSurface, chosenSpec.fps, handler)
                }

                override fun onDisconnected(device: CameraDevice) {
                    onLog("Camera $cameraId disconnected")
                    runCatching { device.close() }
                    cameraDevice = null
                    onError("ERR: camera disconnected")
                }

                override fun onError(device: CameraDevice, error: Int) {
                    onLog("Camera2 error code=$error")
                    runCatching { device.close() }
                    cameraDevice = null
                    this@VideoStreamPipeline.onError("ERR: camera error $error")
                }
            }, handler)
        } catch (se: SecurityException) {
            onLog("Camera permission denied: ${se.message}")
            onError("ERR: camera denied")
            stop()
        } catch (e: Exception) {
            onLog("openCamera failed: ${e.message}")
            onError("ERR: camera open failed")
            stop()
        }
    }

    private fun configureEncoderWithFallback(
        preset: ResolutionPreset,
        codec: VideoCodec,
        handler: Handler,
        sender: TcpStreamClient
    ): Triple<MediaCodec, Surface, EncoderSpec>? {
        val candidates = listOf(
            EncoderSpec(preset.width, preset.height, preset.fps, preset.bitrateBps, codec, true),
            EncoderSpec(1920, 1080, 30, 10_000_000, VideoCodec.H264, false),
            EncoderSpec(1280, 720, 30, 6_000_000, VideoCodec.H264, false)
        )

        for (spec in candidates) {
            var encoder: MediaCodec? = null
            try {
                val format = MediaFormat.createVideoFormat(spec.codec.mimeType, spec.width, spec.height).apply {
                    setInteger(MediaFormat.KEY_COLOR_FORMAT, MediaCodecInfo.CodecCapabilities.COLOR_FormatSurface)
                    setInteger(MediaFormat.KEY_BIT_RATE, spec.bitrateBps)
                    setInteger(MediaFormat.KEY_FRAME_RATE, spec.fps)
                    setInteger(MediaFormat.KEY_I_FRAME_INTERVAL, 1)
                    if (spec.includeBitrateMode) {
                        setInteger(MediaFormat.KEY_BITRATE_MODE, MediaCodecInfo.EncoderCapabilities.BITRATE_MODE_CBR)
                    }
                }

                encoder = MediaCodec.createEncoderByType(spec.codec.mimeType)
                encoder.setCallback(object : MediaCodec.Callback() {
                    override fun onInputBufferAvailable(mc: MediaCodec, index: Int) {}

                    override fun onOutputBufferAvailable(mc: MediaCodec, index: Int, info: MediaCodec.BufferInfo) {
                        if (!isStreaming) return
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
                        } catch (e: Exception) {
                            onLog("Encoder buffer error: ${e.message}")
                        } finally {
                            runCatching { mc.releaseOutputBuffer(index, false) }
                        }
                    }

                    override fun onError(mc: MediaCodec, e: MediaCodec.CodecException) {
                        onLog("MediaCodec async error: ${e.message}")
                        this@VideoStreamPipeline.onError("ERR: codec failed")
                    }

                    override fun onOutputFormatChanged(mc: MediaCodec, format: MediaFormat) {
                        onLog("Encoder active: ${spec.codec.label} ${spec.width}x${spec.height}@${spec.fps}")
                    }
                }, handler)

                encoder.configure(format, null, null, MediaCodec.CONFIGURE_FLAG_ENCODE)
                val inputSurface = encoder.createInputSurface()
                encoder.start()
                onLog("MediaCodec configured ${spec.codec.label} ${spec.width}x${spec.height}@${spec.fps}")
                return Triple(encoder, inputSurface, spec)
            } catch (e: Exception) {
                onLog("Codec fallback from ${spec.width}x${spec.height}@${spec.fps}: ${e.javaClass.simpleName}")
                runCatching { encoder?.release() }
            }
        }
        return null
    }

    private fun createSession(
        device: CameraDevice,
        encodeSurface: Surface,
        fps: Int,
        handler: Handler,
        includePreview: Boolean = true
    ) {
        val validPreview = if (includePreview) previewSurface?.takeIf { it.isValid } else null
        val targets = buildList {
            add(encodeSurface)
            if (validPreview != null) add(validPreview)
        }
        try {
            @Suppress("DEPRECATION")
            device.createCaptureSession(targets, object : CameraCaptureSession.StateCallback() {
                override fun onConfigured(session: CameraCaptureSession) {
                    if (!isStreaming) {
                        runCatching { session.close() }
                        return
                    }
                    captureSession = session
                    onLog("CaptureSession configured (${targets.size} surfaces)")
                    applyRepeatingRequest(fps, includePreview = validPreview != null)
                }

                override fun onConfigureFailed(session: CameraCaptureSession) {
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
        } catch (e: Exception) {
            if (validPreview != null) {
                onLog("Preview surface failed (${e.message}); retrying encoder-only")
                previewSurface = null
                createSession(device, encodeSurface, fps, handler, includePreview = false)
            } else {
                onLog("createCaptureSession exception: ${e.message}")
                onError("ERR: session exception")
            }
        }
    }

    fun updateControls(controls: CameraControls, targetFps: Int = activeFps) {
        currentControls = controls
        if (isStreaming) {
            cameraHandler?.post { applyRepeatingRequest(targetFps, includePreview = previewSurface?.isValid == true) }
        }
    }

    private fun applyRepeatingRequest(targetFps: Int, includePreview: Boolean) {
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
        } catch (e: CameraAccessException) {
            onLog("Repeating request CameraAccess: ${e.message}")
            onError("ERR: camera access lost")
        } catch (e: IllegalStateException) {
            onLog("Repeating request state error: ${e.message}")
        } catch (e: IllegalArgumentException) {
            onLog("Repeating request arg error: ${e.message}")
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
        isStreaming = false
        runCatching { captureSession?.stopRepeating() }
        runCatching { captureSession?.close() }
        captureSession = null

        runCatching { cameraDevice?.close() }
        cameraDevice = null

        runCatching { mediaCodec?.stop() }
        runCatching { mediaCodec?.release() }
        mediaCodec = null
        runCatching { encoderSurface?.release() }
        encoderSurface = null
        codecConfigBytes = null

        tcpClient?.destroy()
        tcpClient = null

        cameraThread?.quitSafely()
        cameraThread = null
        cameraHandler = null
        onStats(0f, 0f)
    }

    private fun kelvinToRggbGains(kelvin: Int): RggbChannelVector {
        val shift = (kelvin.coerceIn(2500, 8500) - 5600) / 3000f
        val red = (1.6f + shift * 0.55f).coerceIn(0.9f, 2.5f)
        val blue = (1.6f - shift * 0.55f).coerceIn(0.9f, 2.5f)
        return RggbChannelVector(red, 1.0f, 1.0f, blue)
    }
}

package dev.phonecam.app.camera

import android.annotation.SuppressLint
import android.graphics.Rect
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
import dev.phonecam.app.model.LensType
import dev.phonecam.app.model.ResolutionPreset
import dev.phonecam.app.model.VideoCodec
import dev.phonecam.app.network.TcpStreamClient
import kotlin.math.roundToInt

class VideoStreamPipeline(
    private val cameraManager: CameraManager,
    private val onStats: (fps: Float, bitrateMbps: Float) -> Unit,
    private val onError: (String) -> Unit
) {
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
    private var currentCodec = VideoCodec.H264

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
        currentCodec = codec
        previewSurface = localPreviewSurface

        val thread = HandlerThread("PhoneCam-Camera2").apply { start() }
        cameraThread = thread
        val handler = Handler(thread.looper)
        cameraHandler = handler

        try {
            characteristics = cameraManager.getCameraCharacteristics(cameraId)
            val sender = TcpStreamClient(host, port) { err ->
                onError(err)
            }.also { it.start() }
            tcpClient = sender

            val format = MediaFormat.createVideoFormat(codec.mimeType, preset.width, preset.height).apply {
                setInteger(MediaFormat.KEY_COLOR_FORMAT, MediaCodecInfo.CodecCapabilities.COLOR_FormatSurface)
                setInteger(MediaFormat.KEY_BIT_RATE, preset.bitrateBps)
                setInteger(MediaFormat.KEY_FRAME_RATE, preset.fps)
                setInteger(MediaFormat.KEY_I_FRAME_INTERVAL, 1)
                setInteger(MediaFormat.KEY_BITRATE_MODE, MediaCodecInfo.EncoderCapabilities.BITRATE_MODE_CBR)
            }

            val encoder = MediaCodec.createEncoderByType(codec.mimeType)
            encoder.setCallback(object : MediaCodec.Callback() {
                override fun onInputBufferAvailable(mc: MediaCodec, index: Int) {}

                override fun onOutputBufferAvailable(mc: MediaCodec, index: Int, info: MediaCodec.BufferInfo) {
                    if (!isStreaming) return
                    try {
                        val buf = mc.getOutputBuffer(index)
                        if (buf != null && info.size > 0) {
                            buf.position(info.offset)
                            buf.limit(info.offset + info.size)

                            val codecFlag = if (currentCodec == VideoCodec.H265) TcpStreamClient.FLAG_HEVC else 0
                            val isConfig = (info.flags and MediaCodec.BUFFER_FLAG_CODEC_CONFIG) != 0
                            val isKey = (info.flags and MediaCodec.BUFFER_FLAG_KEY_FRAME) != 0

                            if (isConfig) {
                                val cfg = ByteArray(info.size)
                                buf.get(cfg)
                                codecConfigBytes = cfg
                                sender.send(java.nio.ByteBuffer.wrap(cfg), cfg.size, TcpStreamClient.FLAG_CONFIG or codecFlag)
                            } else {
                                if (isKey) {
                                    codecConfigBytes?.let { cfg ->
                                        sender.send(java.nio.ByteBuffer.wrap(cfg), cfg.size, TcpStreamClient.FLAG_CONFIG or codecFlag)
                                    }
                                }
                                var flags = codecFlag
                                if (isKey) flags = flags or TcpStreamClient.FLAG_KEYFRAME
                                sender.send(buf, info.size, flags)
                                recordFrameStats(info.size)
                            }
                        }
                    } catch (e: Exception) {
                        onError("Encoder output error: ${e.message}")
                    } finally {
                        runCatching { mc.releaseOutputBuffer(index, false) }
                    }
                }

                override fun onError(mc: MediaCodec, e: MediaCodec.CodecException) {
                    this@VideoStreamPipeline.onError("MediaCodec error: ${e.message}")
                }

                override fun onOutputFormatChanged(mc: MediaCodec, format: MediaFormat) {}
            }, handler)

            encoder.configure(format, null, null, MediaCodec.CONFIGURE_FLAG_ENCODE)
            val inputSurface = encoder.createInputSurface()
            encoder.start()

            mediaCodec = encoder
            encoderSurface = inputSurface
            isStreaming = true
            windowStartNs = System.nanoTime()
            framesInWindow = 0
            bytesInWindow = 0L

            cameraManager.openCamera(cameraId, object : CameraDevice.StateCallback() {
                override fun onOpened(device: CameraDevice) {
                    cameraDevice = device
                    createSession(device, inputSurface, preset.fps, handler)
                }

                override fun onDisconnected(device: CameraDevice) {
                    device.close()
                    cameraDevice = null
                }

                override fun onError(device: CameraDevice, error: Int) {
                    device.close()
                    cameraDevice = null
                    onError("Camera2 device error ($error)")
                }
            }, handler)
        } catch (e: Exception) {
            onError("Failed to start pipeline: ${e.message}")
            stop()
        }
    }

    private fun createSession(device: CameraDevice, encodeSurface: Surface, fps: Int, handler: Handler) {
        val targets = buildList {
            add(encodeSurface)
            previewSurface?.takeIf { it.isValid }?.let { add(it) }
        }
        @Suppress("DEPRECATION")
        device.createCaptureSession(targets, object : CameraCaptureSession.StateCallback() {
            override fun onConfigured(session: CameraCaptureSession) {
                captureSession = session
                applyRepeatingRequest(fps)
            }

            override fun onConfigureFailed(session: CameraCaptureSession) {
                onError("Camera2 capture session configuration failed")
            }
        }, handler)
    }

    fun updateControls(controls: CameraControls, targetFps: Int = 60) {
        currentControls = controls
        if (isStreaming) {
            cameraHandler?.post { applyRepeatingRequest(targetFps) }
        }
    }

    private fun applyRepeatingRequest(targetFps: Int) {
        val device = cameraDevice ?: return
        val session = captureSession ?: return
        val encSurface = encoderSurface ?: return
        val chars = characteristics ?: return

        try {
            val builder = device.createCaptureRequest(CameraDevice.TEMPLATE_RECORD).apply {
                addTarget(encSurface)
                previewSurface?.takeIf { it.isValid }?.let { addTarget(it) }

                set(CaptureRequest.CONTROL_MODE, CameraMetadata.CONTROL_MODE_AUTO)
                set(CaptureRequest.CONTROL_AE_TARGET_FPS_RANGE, Range(minOf(30, targetFps), targetFps))

                // Exposure / Manual ISO + Shutter
                if (currentControls.iso != null || currentControls.shutterSpeedNs != null) {
                    set(CaptureRequest.CONTROL_AE_MODE, CameraMetadata.CONTROL_AE_MODE_OFF)
                    currentControls.iso?.let { iso ->
                        val isoRange = chars.get(CameraCharacteristics.SENSOR_INFO_SENSITIVITY_RANGE)
                        val clamped = isoRange?.clamp(iso) ?: iso
                        set(CaptureRequest.SENSOR_SENSITIVITY, clamped)
                    }
                    currentControls.shutterSpeedNs?.let { ns ->
                        val expRange = chars.get(CameraCharacteristics.SENSOR_INFO_EXPOSURE_TIME_RANGE)
                        val clamped = expRange?.clamp(ns) ?: ns
                        set(CaptureRequest.SENSOR_EXPOSURE_TIME, clamped)
                    }
                } else {
                    set(CaptureRequest.CONTROL_AE_MODE, CameraMetadata.CONTROL_AE_MODE_ON)
                    val compRange = chars.get(CameraCharacteristics.CONTROL_AE_COMPENSATION_RANGE)
                    if (compRange != null && compRange.upper > compRange.lower) {
                        val comp = (currentControls.exposureNormalized.coerceIn(-1f, 1f) * compRange.upper).roundToInt()
                        set(CaptureRequest.CONTROL_AE_EXPOSURE_COMPENSATION, compRange.clamp(comp))
                    }
                }

                // White Balance
                if (currentControls.autoWhiteBalance) {
                    set(CaptureRequest.CONTROL_AWB_MODE, CameraMetadata.CONTROL_AWB_MODE_AUTO)
                } else {
                    set(CaptureRequest.CONTROL_AWB_MODE, CameraMetadata.CONTROL_AWB_MODE_OFF)
                    set(CaptureRequest.COLOR_CORRECTION_MODE, CameraMetadata.COLOR_CORRECTION_MODE_TRANSFORM_MATRIX)
                    set(CaptureRequest.COLOR_CORRECTION_GAINS, kelvinToRggbGains(currentControls.whiteBalanceKelvin))
                }

                // Zoom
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

                // Autofocus / Manual focus
                if (currentControls.autoFocus) {
                    set(CaptureRequest.CONTROL_AF_MODE, CameraMetadata.CONTROL_AF_MODE_CONTINUOUS_VIDEO)
                } else {
                    set(CaptureRequest.CONTROL_AF_MODE, CameraMetadata.CONTROL_AF_MODE_OFF)
                    val minDist = chars.get(CameraCharacteristics.LENS_INFO_MINIMUM_FOCUS_DISTANCE) ?: 0f
                    set(CaptureRequest.LENS_FOCUS_DISTANCE, currentControls.focusDistance.coerceIn(0f, minDist))
                }

                // Torch
                set(
                    CaptureRequest.FLASH_MODE,
                    if (currentControls.torchEnabled) CameraMetadata.FLASH_MODE_TORCH else CameraMetadata.FLASH_MODE_OFF
                )
            }
            session.setRepeatingRequest(builder.build(), null, cameraHandler)
        } catch (e: Exception) {
            onError("Failed to update Camera2 controls: ${e.message}")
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

        tcpClient?.stop()
        tcpClient = null

        cameraThread?.quitSafely()
        cameraThread = null
        cameraHandler = null
        onStats(0f, 0f)
    }

    private fun kelvinToRggbGains(kelvin: Int): RggbChannelVector {
        // Approximate daylight-centered RGB gain curve over 2500K..8500K
        val shift = (kelvin.coerceIn(2500, 8500) - 5600) / 3000f
        val red = (1.6f + shift * 0.55f).coerceIn(0.9f, 2.5f)
        val blue = (1.6f - shift * 0.55f).coerceIn(0.9f, 2.5f)
        return RggbChannelVector(red, 1.0f, 1.0f, blue)
    }
}

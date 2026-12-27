package dev.phonecam.app.model

enum class LensType(val label: String, val wireId: String) {
    REAR_MAIN("Main", "back"),
    ULTRA_WIDE("Wide", "ultra_wide"),
    TELEPHOTO("Tele", "telephoto"),
    FRONT("Front", "front");

    companion object {
        fun fromWire(value: String?): LensType = when (value?.lowercase()) {
            "front" -> FRONT
            "ultra_wide", "ultrawide", "wide" -> ULTRA_WIDE
            "telephoto", "tele" -> TELEPHOTO
            else -> REAR_MAIN
        }
    }
}

enum class TransportMode(val label: String) {
    USB("USB"),
    WIFI("WIFI")
}

enum class VideoCodec(val label: String, val mimeType: String) {
    H264("H.264", "video/avc"),
    H265("H.265", "video/hevc")
}

enum class ResolutionPreset(val label: String, val width: Int, val height: Int, val fps: Int, val bitrateBps: Int) {
    FHD_60("1080p60", 1920, 1080, 60, 16_000_000),
    FHD_30("1080p30", 1920, 1080, 30, 10_000_000),
    UHD_30("4K30", 3840, 2160, 30, 28_000_000)
}

enum class StreamState(val label: String) {
    IDLE("IDLE"),
    CONNECTING("SYNC"),
    LIVE("LIVE"),
    ERROR("ERROR")
}

data class CameraControls(
    val exposureNormalized: Float = 0f, // -1.0 .. 1.0 mapped to AE compensation range
    val iso: Int? = null,               // null = Auto AE
    val shutterSpeedNs: Long? = null,   // null = Auto AE
    val whiteBalanceKelvin: Int = 5600, // 2500 .. 8500 (5600 = Auto/Neutral)
    val autoWhiteBalance: Boolean = true,
    val zoom: Float = 1.0f,             // 1.0 .. maxZoom
    val autoFocus: Boolean = true,
    val focusDistance: Float = 0f,      // diopters (0 = infinity)
    val torchEnabled: Boolean = false
)

data class PhoneTelemetry(
    val batteryPercent: Int = 100,
    val thermalStatus: String = "nominal",
    val actualFps: Float = 0f,
    val actualBitrateMbps: Float = 0f,
    val width: Int = 1920,
    val height: Int = 1080,
    val activeLens: LensType = LensType.REAR_MAIN
)

data class LensCandidate(
    val type: LensType,
    val cameraId: String,
    val focalLengthMm: Float,
    val sensorOrientation: Int = 90
)

data class DiscoveredHost(
    val host: String,
    val ip: String,
    val wsPort: Int = 8090,
    val ingestPort: Int = 9000,
    val lastSeenMs: Long = System.currentTimeMillis()
)

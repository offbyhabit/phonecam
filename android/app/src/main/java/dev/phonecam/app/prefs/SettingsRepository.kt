package dev.phonecam.app.prefs

import android.content.Context
import dev.phonecam.app.model.LensType
import dev.phonecam.app.model.ResolutionPreset
import dev.phonecam.app.model.TransportMode
import dev.phonecam.app.model.VideoCodec

class SettingsRepository(context: Context) {
    private val prefs = context.getSharedPreferences("phonecam_prefs", Context.MODE_PRIVATE)

    var hostIp: String
        get() = prefs.getString(KEY_HOST_IP, "192.168.1.100") ?: "192.168.1.100"
        set(value) = prefs.edit().putString(KEY_HOST_IP, value.trim()).apply()

    var streamPort: Int
        get() = prefs.getInt(KEY_STREAM_PORT, 9000)
        set(value) = prefs.edit().putInt(KEY_STREAM_PORT, value).apply()

    var wsPort: Int
        get() = prefs.getInt(KEY_WS_PORT, 8090)
        set(value) = prefs.edit().putInt(KEY_WS_PORT, value).apply()

    var transportMode: TransportMode
        get() = runCatching {
            TransportMode.valueOf(prefs.getString(KEY_TRANSPORT, TransportMode.USB.name)!!)
        }.getOrDefault(TransportMode.USB)
        set(value) = prefs.edit().putString(KEY_TRANSPORT, value.name).apply()

    var lensType: LensType
        get() = runCatching {
            LensType.valueOf(prefs.getString(KEY_LENS, LensType.REAR_MAIN.name)!!)
        }.getOrDefault(LensType.REAR_MAIN)
        set(value) = prefs.edit().putString(KEY_LENS, value.name).apply()

    var resolutionPreset: ResolutionPreset
        get() = runCatching {
            ResolutionPreset.valueOf(prefs.getString(KEY_RES, ResolutionPreset.FHD_60.name)!!)
        }.getOrDefault(ResolutionPreset.FHD_60)
        set(value) = prefs.edit().putString(KEY_RES, value.name).apply()

    var codec: VideoCodec
        get() = runCatching {
            VideoCodec.valueOf(prefs.getString(KEY_CODEC, VideoCodec.H264.name)!!)
        }.getOrDefault(VideoCodec.H264)
        set(value) = prefs.edit().putString(KEY_CODEC, value.name).apply()

    var dimScreen: Boolean
        get() = prefs.getBoolean(KEY_DIM_SCREEN, false)
        set(value) = prefs.edit().putBoolean(KEY_DIM_SCREEN, value).apply()

    fun effectiveHost(): String = if (transportMode == TransportMode.USB) "127.0.0.1" else hostIp

    companion object {
        private const val KEY_HOST_IP = "host_ip"
        private const val KEY_STREAM_PORT = "stream_port"
        private const val KEY_WS_PORT = "ws_port"
        private const val KEY_TRANSPORT = "transport_mode"
        private const val KEY_LENS = "lens_type"
        private const val KEY_RES = "resolution_preset"
        private const val KEY_CODEC = "video_codec"
        private const val KEY_DIM_SCREEN = "dim_screen"
    }
}

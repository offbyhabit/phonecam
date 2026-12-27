package dev.phonecam.app.network

import dev.phonecam.app.model.CameraControls
import dev.phonecam.app.model.LensType
import dev.phonecam.app.model.PhoneTelemetry
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import org.json.JSONObject
import java.net.ConnectException
import java.net.SocketTimeoutException
import java.net.UnknownHostException
import java.util.concurrent.TimeUnit

class ControlWebSocketClient(
    private val onConnected: () -> Unit,
    private val onDisconnected: (String?) -> Unit,
    private val onLog: (String) -> Unit,
    private val onControlsUpdate: (CameraControls) -> Unit,
    private val onLensSwitch: (LensType) -> Unit
) {
    private val client = OkHttpClient.Builder()
        .pingInterval(15, TimeUnit.SECONDS)
        .connectTimeout(3, TimeUnit.SECONDS)
        .writeTimeout(3, TimeUnit.SECONDS)
        .readTimeout(0, TimeUnit.MILLISECONDS)
        .build()

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    @Volatile
    private var webSocket: WebSocket? = null
    private var reconnectJob: Job? = null
    private var latestControls = CameraControls()
    @Volatile
    private var targetHost: String = "127.0.0.1"
    @Volatile
    private var targetPort: Int = 8090
    @Volatile
    private var shouldStayConnected = false

    fun connect(host: String, port: Int = 8090) {
        targetHost = host.ifBlank { "127.0.0.1" }
        targetPort = port
        shouldStayConnected = true
        reconnectJob?.cancel()

        scope.launch {
            openSocket()
        }
    }

    private fun openSocket() {
        runCatching { webSocket?.close(1000, "reconnecting") }
        webSocket = null

        val url = "ws://$targetHost:$targetPort/ws"
        onLog("WS connecting $url")
        val req = runCatching { Request.Builder().url(url).build() }.getOrElse { err ->
            val msg = "ERR: invalid ws url"
            onLog("$msg (${err.message})")
            onDisconnected(msg)
            return
        }

        webSocket = client.newWebSocket(req, object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) {
                onLog("WS connected $targetHost:$targetPort")
                onConnected()
            }

            override fun onMessage(webSocket: WebSocket, text: String) {
                handleIncomingJson(text)
            }

            override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                onLog("WS closed ($code)")
                onDisconnected(null)
                scheduleReconnect()
            }

            override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                val msg = formatWsError(t)
                onLog("WS $msg")
                onDisconnected(msg)
                scheduleReconnect()
            }
        })
    }

    private fun scheduleReconnect() {
        if (!shouldStayConnected) return
        reconnectJob?.cancel()
        reconnectJob = scope.launch {
            delay(4000)
            if (shouldStayConnected) {
                openSocket()
            }
        }
    }

    fun sendTelemetry(telemetry: PhoneTelemetry, streaming: Boolean) {
        val ws = webSocket ?: return
        scope.launch {
            runCatching {
                val payload = JSONObject().apply {
                    put("batteryPercent", telemetry.batteryPercent)
                    put("thermalStatus", telemetry.thermalStatus)
                    put("actualFps", telemetry.actualFps.toDouble())
                    put("bitrateMbps", telemetry.actualBitrateMbps.toDouble())
                    put("width", telemetry.width)
                    put("height", telemetry.height)
                    put("activeLens", telemetry.activeLens.wireId)
                    put("streaming", streaming)
                }
                val msg = JSONObject().apply {
                    put("type", "android_telemetry")
                    put("payload", payload)
                }
                ws.send(msg.toString())
            }
        }
    }

    fun disconnect() {
        shouldStayConnected = false
        reconnectJob?.cancel()
        scope.launch {
            runCatching { webSocket?.close(1000, "client closing") }
            webSocket = null
        }
    }

    fun destroy() {
        disconnect()
        scope.cancel()
    }

    private fun formatWsError(t: Throwable): String = when (t) {
        is ConnectException -> "ERR: ws refused"
        is SocketTimeoutException -> "ERR: ws timeout"
        is UnknownHostException -> "ERR: invalid host"
        else -> "ERR: ${t.message?.take(28) ?: "ws disconnected"}"
    }

    private fun handleIncomingJson(raw: String) {
        runCatching {
            val root = JSONObject(raw)
            val type = root.optString("type")
            val data = root.optJSONObject("data") ?: return

            when (type) {
                "init" -> data.optJSONObject("state")?.let { applyBackendState(it) }
                "state" -> applyBackendState(data)
                "camera_control" -> applyCameraControlPayload(data)
            }
        }
    }

    private fun applyBackendState(stateObj: JSONObject) {
        stateObj.optJSONObject("connection")?.let { conn ->
            if (conn.has("cameraFacing")) {
                onLensSwitch(LensType.fromWire(conn.optString("cameraFacing")))
            }
        }

        stateObj.optJSONObject("adjustments")?.let { adj ->
            var next = latestControls
            if (adj.has("exposure")) {
                next = next.copy(exposureNormalized = adj.optDouble("exposure", 0.0).toFloat())
            }
            if (adj.has("whiteBalance")) {
                val wb = adj.optInt("whiteBalance", 5600)
                next = next.copy(whiteBalanceKelvin = wb, autoWhiteBalance = wb == 5600)
            }
            if (adj.has("zoom")) {
                next = next.copy(zoom = adj.optDouble("zoom", 1.0).toFloat())
            }
            if (next != latestControls) {
                latestControls = next
                onControlsUpdate(next)
            }
        }
    }

    private fun applyCameraControlPayload(payload: JSONObject) {
        if (payload.has("lens")) {
            onLensSwitch(LensType.fromWire(payload.optString("lens")))
        }
        var next = latestControls
        if (payload.has("exposure")) {
            next = next.copy(exposureNormalized = payload.optDouble("exposure", 0.0).toFloat())
        }
        if (payload.has("iso")) {
            val iso = payload.optInt("iso", 0)
            next = next.copy(iso = if (iso > 0) iso else null)
        }
        if (payload.has("shutterSpeedNs")) {
            val shutter = payload.optLong("shutterSpeedNs", 0L)
            next = next.copy(shutterSpeedNs = if (shutter > 0L) shutter else null)
        }
        if (payload.has("whiteBalance")) {
            val wb = payload.optInt("whiteBalance", 5600)
            next = next.copy(whiteBalanceKelvin = wb, autoWhiteBalance = wb == 5600)
        }
        if (payload.has("zoom")) {
            next = next.copy(zoom = payload.optDouble("zoom", 1.0).toFloat())
        }
        if (payload.has("autoFocus")) {
            next = next.copy(autoFocus = payload.optBoolean("autoFocus", true))
        }
        if (payload.has("focusDistance")) {
            next = next.copy(focusDistance = payload.optDouble("focusDistance", 0.0).toFloat())
        }
        if (payload.has("torch")) {
            next = next.copy(torchEnabled = payload.optBoolean("torch", false))
        }
        latestControls = next
        onControlsUpdate(next)
    }
}

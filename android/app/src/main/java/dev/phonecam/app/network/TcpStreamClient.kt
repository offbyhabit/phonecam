package dev.phonecam.app.network

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import java.io.BufferedOutputStream
import java.io.DataOutputStream
import java.io.IOException
import java.net.ConnectException
import java.net.InetSocketAddress
import java.net.NoRouteToHostException
import java.net.Socket
import java.net.SocketTimeoutException
import java.net.UnknownHostException
import java.nio.ByteBuffer
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Streams length-prefixed H.264/H.265 frames over TCP on Dispatchers.IO.
 * Frame wire format: [uint32 big-endian payloadLength][uint8 flags][payload bytes]
 */
class TcpStreamClient(
    private val host: String,
    private val port: Int,
    private val onConnected: () -> Unit,
    private val onLog: (String) -> Unit,
    private val onError: (String) -> Unit
) {
    private data class Packet(val flags: Int, val data: ByteArray)

    private val running = AtomicBoolean(false)
    private val queue = ArrayBlockingQueue<Packet>(90)
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private var senderJob: Job? = null
    @Volatile
    private var socket: Socket? = null

    fun start() {
        if (!running.compareAndSet(false, true)) return
        senderJob = scope.launch {
            var attempt = 0
            while (isActive && running.get()) {
                attempt++
                try {
                    onLog("TCP connecting $host:$port (attempt $attempt)")
                    val sock = Socket()
                    sock.tcpNoDelay = true
                    sock.sendBufferSize = 512 * 1024
                    sock.connect(InetSocketAddress(host, port), CONNECT_TIMEOUT_MS)
                    socket = sock
                    attempt = 0
                    onLog("TCP connected $host:$port")
                    onConnected()

                    val out = DataOutputStream(BufferedOutputStream(sock.getOutputStream(), 65536))
                    while (isActive && running.get()) {
                        val pkt = queue.poll(500, TimeUnit.MILLISECONDS) ?: continue
                        out.writeInt(pkt.data.size)
                        out.writeByte(pkt.flags)
                        out.write(pkt.data)
                        if (queue.isEmpty()) {
                            out.flush()
                        }
                    }
                } catch (_: InterruptedException) {
                    break
                } catch (e: Exception) {
                    if (!running.get()) break
                    val friendly = formatTcpError(e)
                    onLog("TCP $friendly ($host:$port)")
                    onError(friendly)
                    closeSocket()
                    delay(2000)
                }
            }
            closeSocket()
        }
    }

    fun send(buffer: ByteBuffer, size: Int, flags: Int) {
        if (!running.get() || size <= 0) return
        val bytes = ByteArray(size)
        buffer.get(bytes)
        val pkt = Packet(flags, bytes)
        if (!queue.offer(pkt)) {
            val head = queue.peek()
            if (head != null && (head.flags and FLAG_CONFIG) == 0) {
                queue.poll()
                queue.offer(pkt)
            }
        }
    }

    fun stop() {
        if (!running.compareAndSet(true, false)) return
        senderJob?.cancel()
        closeSocket()
        queue.clear()
        senderJob = null
    }

    fun destroy() {
        stop()
        scope.cancel()
    }

    private fun closeSocket() {
        runCatching { socket?.close() }
        socket = null
    }

    private fun formatTcpError(e: Exception): String = when (e) {
        is ConnectException -> "ERR: connection refused"
        is SocketTimeoutException -> "ERR: tcp timeout"
        is UnknownHostException -> "ERR: invalid host"
        is NoRouteToHostException -> "ERR: host unreachable"
        is IOException -> "ERR: ${e.message?.take(32) ?: "tcp disconnected"}"
        else -> "ERR: ${e.message?.take(32) ?: "tcp failed"}"
    }

    companion object {
        private const val CONNECT_TIMEOUT_MS = 3000
        const val FLAG_CONFIG = 0x01
        const val FLAG_KEYFRAME = 0x02
        const val FLAG_HEVC = 0x04
    }
}

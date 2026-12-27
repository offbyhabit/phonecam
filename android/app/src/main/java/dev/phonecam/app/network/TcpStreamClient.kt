package dev.phonecam.app.network

import java.io.BufferedOutputStream
import java.io.DataOutputStream
import java.io.IOException
import java.net.InetSocketAddress
import java.net.Socket
import java.nio.ByteBuffer
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Streams length-prefixed H.264/H.265 frames over TCP to the Go backend ingest listener.
 * Frame wire format: [uint32 big-endian payloadLength][uint8 flags][payload bytes]
 *   flags bit 0 (0x01): codec config (SPS/PPS/VPS)
 *   flags bit 1 (0x02): keyframe (IDR)
 *   flags bit 2 (0x04): H.265 / HEVC (0 = H.264 / AVC)
 */
class TcpStreamClient(
    private val host: String,
    private val port: Int,
    private val onError: (String) -> Unit
) {
    private data class Packet(val flags: Int, val data: ByteArray)

    private val running = AtomicBoolean(false)
    private val queue = ArrayBlockingQueue<Packet>(90)
    private var workerThread: Thread? = null
    private var socket: Socket? = null

    fun start() {
        if (!running.compareAndSet(false, true)) return
        workerThread = Thread({
            try {
                val sock = Socket()
                sock.tcpNoDelay = true
                sock.sendBufferSize = 512 * 1024
                sock.connect(InetSocketAddress(host, port), 4000)
                socket = sock

                val out = DataOutputStream(BufferedOutputStream(sock.getOutputStream(), 65536))
                while (running.get()) {
                    val pkt = queue.take()
                    out.writeInt(pkt.data.size)
                    out.writeByte(pkt.flags)
                    out.write(pkt.data)
                    if (queue.isEmpty()) {
                        out.flush()
                    }
                }
            } catch (ie: InterruptedException) {
                // Normal stop
            } catch (e: IOException) {
                if (running.get()) {
                    onError("TCP stream error ($host:$port): ${e.message ?: "disconnected"}")
                }
            } finally {
                closeSocket()
            }
        }, "PhoneCam-TCP-Sender").apply { start() }
    }

    fun send(buffer: ByteBuffer, size: Int, flags: Int) {
        if (!running.get() || size <= 0) return
        val bytes = ByteArray(size)
        buffer.get(bytes)
        val pkt = Packet(flags, bytes)
        if (!queue.offer(pkt)) {
            // Drop oldest non-config frame under backpressure to preserve low latency.
            val head = queue.peek()
            if (head != null && (head.flags and FLAG_CONFIG) == 0) {
                queue.poll()
                queue.offer(pkt)
            }
        }
    }

    fun stop() {
        if (!running.compareAndSet(true, false)) return
        workerThread?.interrupt()
        closeSocket()
        queue.clear()
        workerThread = null
    }

    private fun closeSocket() {
        try {
            socket?.close()
        } catch (_: IOException) {
        }
        socket = null
    }

    companion object {
        const val FLAG_CONFIG = 0x01
        const val FLAG_KEYFRAME = 0x02
        const val FLAG_HEVC = 0x04
    }
}

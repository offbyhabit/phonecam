# PhoneCam — Linux Virtual Camera Controller & Android Companion

Turn your smartphone into a low-latency, high-quality Linux webcam (`/dev/video10`) over **USB** or **Wi-Fi**, controlled from a **Liquid Glass** web interface and an optional **native Android companion app**.

---

## Architecture

- **Go Backend (`cmd/phonecam`, `internal/`)**
  - **Ingest & Pipeline (`internal/pipeline/`)**: Supports Android `scrcpy` camera capture (USB `--select-usb` or Wi-Fi `--tcpip` / Wireless Debugging TLS), RTSP/SRT fallback, and raw TCP H.264/H.265 streaming (`-ingest-addr :9000`) from the companion app into `v4l2loopback` (`/dev/video10`).
  - **Dual-Output Filter Graph**: Real-time `ffmpeg` adjustments (exposure, white balance, sharpness, vignette, brightness, contrast, saturation, digital zoom, color LUTs, film grain, mirror) with a modular backend AI background blur/replacement stage (`internal/pipeline/ai_stage.go`) and a low-latency MJPEG web preview (`/stream/preview.mjpg`).
  - **WebSocket Control Server (`internal/ws/`, `internal/server/`)**: Zero-dependency RFC 6455 WebSocket server on `:8090` synchronizing web UI adjustments and Android Camera2 controls/telemetry.
- **Liquid Glass Web UI (`web/`)**
  - Embedded static assets powered locally by `liquidglass.dev` (`web/lib/glass-webgl.js`, `components.js`, `liquid-glass.js`) for live WebGL optical refraction over the preview stream.
- **Native Android Companion App (`android/`)**
  - Kotlin + Jetpack Compose + Camera2 + `MediaCodec` (`H.264` / `H.265` up to `1080p60` / `4K30`), OLED `#080808` power-saving UI with Liquid Glass overlays, lens switcher (`Main`, `Wide`, `Tele`, `Front`), and live Camera2 control sync.

---

## Quick Install (Arch / CachyOS)

```bash
sudo pacman -S go ffmpeg scrcpy android-tools v4l2loopback-dkms
```

Create the Linux virtual camera device (`/dev/video10`):

```bash
sudo modprobe v4l2loopback devices=1 video_nr=10 card_label="PhoneCam Virtual Camera" exclusive_caps=1
```

Build and run the Go controller:

```bash
go build -o bin/phonecam ./cmd/phonecam
./bin/phonecam -addr :8090 -device /dev/video10
```

Open `http://localhost:8090` in Chromium / Chrome / Firefox. (Use `./bin/phonecam -demo` to test the UI and filter graph without a phone.)

---

## Connecting Your Phone

### Option 1: Wi-Fi (`192.168.0.x` via Wireless Debugging or `adb tcpip`)

Ensure your phone and Linux PC are on the same Wi-Fi network (`192.168.0.x`):

1. **Android 11+ Wireless Debugging (recommended, no cable):**
   - Enable **Developer options → Wireless debugging**.
   - Tap **Pair device with pairing code** once, then run `adb pair <PHONE_IP>:<PAIRING_PORT>`.
   - Connect via `adb connect <PHONE_IP>:<PORT>` (check `adb devices -l`).
2. **Or fixed TCP port `5555` (one-time USB cable):**
   ```bash
   adb tcpip 5555
   ```
3. In PhoneCam (`http://localhost:8090`), open **Link → WiFi**, enter your phone's IP (e.g. `192.168.0.6`) and port (or leave blank to auto-pick your active Wireless Debugging session), and click **Apply**.

### Option 2: USB (`adb reverse` / `scrcpy`)

- For `scrcpy` USB mode: plug in your phone with **USB debugging** enabled, select **Link → USB**, and click **Apply**.
- For the native Android companion app over USB (`adb reverse`):
  ```bash
  adb reverse tcp:8090 tcp:8090   # WebSocket control & telemetry
  adb reverse tcp:9000 tcp:9000   # Hardware H.264/H.265 TCP stream
  ```

---

## Installing the Android Companion APK

Download the latest signed release APK from the repository's **GitHub Releases** page (built automatically by `.github/workflows/android-apk.yml` on tagged releases):

1. Open **Releases** on GitHub and download `app-release.apk`.
2. Install via ADB (or tap the APK on your phone):
   ```bash
   adb install -r app-release.apk
   ```
3. Launch **PhoneCam**, grant Camera permission, select **USB** or **WiFi** (enter your Linux host IP, e.g. `192.168.0.7`), and tap **Start Stream**.

---

## Verification & Tests

```bash
go vet ./...
go test -v -race ./...
```

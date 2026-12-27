# PhoneCam Android Companion

Minimalist native Android companion app (Kotlin, Jetpack Compose, Camera2 + MediaCodec) that streams hardware-encoded H.264/H.265 video to the Linux Go `phonecam` backend and syncs live camera controls over WebSocket.

## Features
- **Hardware MediaCodec Encoding**: Streams 1080p60, 1080p30, or 4K30 (`H.264` / `H.265`) from `Main`, `Wide`, `Tele`, or `Front` lenses discovered via `CameraManager`.
- **Two Local Transports**:
  - **USB**: Connects to `127.0.0.1` over `adb reverse` (zero network overhead).
  - **WiFi**: Connects to the Linux host LAN IP (persisted in `SharedPreferences`).
- **Live Camera2 Control Sync**: Connects to `ws://<host>:8090/ws` and applies exposure compensation, manual ISO/shutter, white balance, zoom, AF/manual focus, torch, and lens switches without restarting the encoder.
- **OLED Battery-Saving UI**: Pure `#080808` interface with `FLAG_KEEP_SCREEN_ON`, an `OLED Dim` toggle, single telemetry status pill (`LIVE`/`IDLE`/`ERROR`, transport, FPS, bitrate, battery %), and periodic thermal/battery telemetry reporting.

## Build & Install

Open `/mnt/Data/Projects/phonecam/android` in Android Studio or build with Gradle (JDK 17 + Android SDK 35):

```bash
./gradlew assembleDebug
adb install -r app/build/outputs/apk/debug/app-debug.apk
```

## USB Mode (`adb reverse`)

```bash
adb reverse tcp:8090 tcp:8090   # WebSocket control sync
adb reverse tcp:9000 tcp:9000   # Length-prefixed H.264 video ingest
```

Start the Go backend with Android mode enabled or switch to `android` mode, then tap **Start Stream** in the app.

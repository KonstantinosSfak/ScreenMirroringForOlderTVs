# Beam

Mirror your laptop screen to a TV over Wi‑Fi, with sound, on TVs that have no built‑in screen mirroring.

The laptop captures its screen in Chrome and streams it to the TV with WebRTC. A small Go server introduces the two devices to each other and includes a relay for networks where they can't reach each other directly.

## What's in here

```
server/   Go server: hands out TV codes, passes setup messages, runs the relay
web/      sender.html (laptop page) and tv.html (TV page)
tv-app/   Google TV app (Kotlin) that shows tv.html full screen
```

## Run it

1. Start the server from the project folder:
   ```
   go run ./server
   ```
2. Open the TV app (or `http://localhost:8080/tv.html` in a browser window). It shows a 4‑digit code.
3. On the laptop, open `http://localhost:8080/sender.html`, type the code, and click **Share my screen**.

### TV app

Open the `tv-app` folder in Android Studio and run it on a Google TV device or emulator. In the emulator, the app reaches the server at `10.0.2.2:8080` (the emulator's address for the computer it runs on).

## Network ports

| Port | Used for |
|---|---|
| 8080 (TCP) | Web pages and setup messages |
| 3478 (UDP and TCP) | Relay |
| 50000–50199 (UDP) | Relay traffic |

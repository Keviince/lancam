# LanCam

[中文](README.md) · **English** · [Download for Windows](https://github.com/Keviince/lancam/releases/latest)

Use a phone or tablet as a webcam on a Windows PC on the same local network. Each mobile device selects a channel in its browser, and Windows exposes each channel as a separate virtual camera.

## Download

Both packages support **Windows 11 x64**. Download them from [GitHub Releases](https://github.com/Keviince/lancam/releases/latest). The release also includes `SHA256SUMS.txt` so you can verify downloads with PowerShell's `Get-FileHash`.

| Package | Start | Remove |
| --- | --- | --- |
| `LanCam-Windows-x64-Setup.exe` | Run the installer and approve the administrator prompt. Open **LanCam** from the Start menu. | Use Windows **Settings → Apps → Installed apps**, or choose **Uninstall LanCam** in the Start menu. |
| `LanCam-Windows-x64-Portable.zip` | Extract the entire archive to a writable folder and run **Start LanCam.cmd**. The first run and the first run after moving the folder require administrator approval to register the camera and configure the firewall. Settings are stored in `data` under the extracted folder. | Quit LanCam and any app using the cameras, then run **Remove Virtual Camera.cmd** and approve the prompt. You can then delete the folder. |

## Connect a phone or tablet

1. Connect the mobile device and Windows PC to the same network. Follow the [LanCam signaling service guide](https://github.com/Keviince/lancam-signal/blob/main/README.en.md) to deploy the separate service with a trusted HTTPS hostname and a `HOST_KEY`.
2. Enter the signaling service's HTTPS base URL and key in LanCam's HTTPS pairing settings. Scan the QR code when it appears. Use Safari on iPhone or iPad, or Chrome on Android.
3. Select an available channel, camera, quality, and codec in the mobile page. Start sharing and allow camera access. Keep the page in the foreground.
4. In your recording or meeting app, select the virtual camera with the matching channel number. The installed version uses names such as **LanCam 01**, and the portable version uses **LanCam Portable 01**. If the camera list was already open, refresh it or reopen the app.

The signaling service serves the mobile page over HTTPS and relays pairing messages. Video travels directly over the local network via WebRTC UDP. LanCam starts with four channels and supports up to eight. You can change the count in the channel settings and restart LanCam. LanCam does not capture microphone audio or record video.

With no signaling service, choose local fallback pairing in LanCam and select the Windows IPv4 address reachable from the mobile device. For the first connection, scan the setup QR code, check the SHA-256 fingerprint shown by LanCam, and follow the prompts to trust the local certificate. On iPhone and iPad, also enable full trust in **Settings → General → About → Certificate Trust Settings**. Devices that already trust the certificate can scan the direct connection QR code.

## Video and troubleshooting

- Sharing requests **1080p at 30 fps** by default. The mobile page offers up to 4K, depending on the browser, Wi-Fi, Windows decoder, and capture format. The desktop console supports H.264, H.265 (HEVC), and AV1. A codec change applies the next time sharing starts. H.265 and AV1 require browser and Windows decoder support.
- Use the mobile page or the Windows preview controls to rotate or mirror a channel. Changes apply to the preview and virtual camera output and synchronize while sharing.
- Use a trusted Windows **Private** network. The installer allows **UDP 8444** for video on private and domain networks from the local subnet. Local fallback pairing also uses **TCP 8080** for certificate setup and **TCP 8443** for the page. Guest Wi-Fi may isolate devices.
- Allow camera access for Windows desktop apps. Windows 11 N requires the Media Feature Pack. If Windows lacks the selected decoder, switch to H.264 or install the appropriate decoder. LanCam uses the default browser for its console when WebView2 is unavailable.
- Close LanCam and apps using the virtual cameras before updating. Run the new installer for the installed version. To migrate portable settings, copy `data` to the new folder and run **Start LanCam.cmd**.

## Build from source

Use Go 1.26.7 or later, MSVC with C++20 support, Windows SDK 10.0.22000 or later, the Microsoft.Web.WebView2 SDK, and NSIS. Open the **x64 Native Tools Command Prompt** for Visual Studio. Extract the WebView2 NuGet package to `.build\webview2-sdk`, or pass its location as `-WebView2Sdk`. Put `makensis.exe` on `PATH`, or pass its location as `-MakeNsis`.

From the folder containing `Build.ps1`, run `powershell -NoProfile -ExecutionPolicy Bypass -File Build.ps1`. The installer and portable ZIP appear in `dist`.

The [Build and publish Windows](https://github.com/Keviince/lancam/actions/workflows/publish-windows.yml) workflow tests and packages pull requests. Pushing a version tag such as `v0.1.0` also creates a GitHub Release. A tag suffix marks it as a prerelease. To run it manually, leave `version` empty for a build or supply an existing tag to publish from that tag.

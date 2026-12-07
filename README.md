# LanCam

**中文** · [English](https://github.com/Keviince/lancam/blob/main/README.en.md) · [下载 Windows 版](https://github.com/Keviince/lancam/releases/latest)

把同一局域网内的手机或平板用作 Windows 摄像头。每台设备在浏览器里选择一个通道，对应 Windows 中一台独立的 LanCam 虚拟摄像头。

## 选择 Windows 版本

两种版本都支持 **Windows 11 x64**，可从 [GitHub Releases](https://github.com/Keviince/lancam/releases/latest) 下载。同一发布附带 `SHA256SUMS.txt`，可用 PowerShell 的 `Get-FileHash` 核对下载文件。

| 版本 | 如何启动 | 如何移除 |
| --- | --- | --- |
| 绿色版 `LanCam-Windows-x64-Portable.zip` | 解压整个 ZIP 到可写目录，双击 **Start LanCam.cmd**。首次运行或移动目录后需要管理员授权，为绿色版注册摄像头组件并配置防火墙。LanCam 的设置保存在解压目录的 `data` 里。 | 退出 LanCam 和使用摄像头的应用，双击 **Remove Virtual Camera.cmd** 并授权，随后可删除解压目录。 |
| 安装版 `LanCam-Windows-x64-Setup.exe` | 运行安装程序，按向导完成并确认管理员授权。以后从开始菜单打开 **LanCam**。 | 在 Windows 的「设置 → 应用 → 已安装的应用」中卸载，或从开始菜单运行 **Uninstall LanCam**。 |

## 开始使用

1. 手机或平板和电脑接入同一个局域网。在控制台的「HTTPS 配对设置」里填写信令服务的 HTTPS 地址和配对密钥。保存后扫码。iPhone / iPad 使用 Safari，Android 使用 Chrome。也可以切换到「本地备用」直接连接 Windows。
2. 在手机页面选择空闲通道、镜头、画质和编码，然后点「开始共享」。保持页面在前台并允许使用相机。多台手机分别选择不同通道。
3. 在采集或会议软件的摄像头菜单里选择同号的设备。安装版显示 **LanCam 01**、**LanCam 02** 等名称，绿色版显示 **LanCam Portable 01**、**LanCam Portable 02** 等名称。Windows 可能在名称后附加“Windows Virtual Camera”。如果应用在 LanCam 启动前已经打开，可以刷新设备列表或重开该应用。

手机和平板都可以在共享页调整「画面旋转」和「水平镜像」。Windows 控制台可以在实时预览下方调整所选通道。共享期间，两端的设置会同步，Windows 预览和虚拟摄像头输出都会应用调整。竖屏画面按比例放入采集软件选择的画幅。

默认提供 **4 路**通道。每路独立传输视频，不采集手机麦克风。支持最多 **8 路**，实际同时可开的路数取决于 Wi-Fi 带宽、手机编码和电脑的解码能力。关闭桌面窗口或点击「退出程序」可停止所有相机共享。

在 Windows 控制台的「通道 → 通道数量设置」中可选择 **1 到 8 路**并保存。退出后重新打开 LanCam 即可应用，命令行指定的 `-slots` 优先于已保存的设置。

## HTTPS 配对

先按 [LanCam 信令服务部署指南](https://github.com/Keviince/lancam-signal) 部署独立信令服务，给它配置手机和 Windows 都信任的 HTTPS 域名和 `HOST_KEY`。在 LanCam 中填写这个域名的 HTTPS 根地址和密钥。信令连通后会显示二维码。

手机扫描二维码后从信令域名加载相机页。信令服务通过 Windows 已建立的 WebSocket 获取内嵌的网页，并使用同一条连接转发配对消息。手机无需手动安装 Windows 证书。相机视频在手机和 Windows 之间走局域网 UDP，访客 Wi-Fi 可能隔离设备。

## 本地备用配对

没有信令服务时，从控制台选择「本地备用」，再选择手机所在网络对应的 Windows IPv4 地址。首次连接扫描「首次配置」，核对证书指纹并按提示信任 Windows 签发的局域网证书。已信任证书的设备可以选择「直接连接」。

## 画质和延迟

- 默认请求 **1080p / 30 fps**，也可选 720p、1080p、1440p 和 4K 档位。H.265 或 AV1 可以尝试 **4K / 60 fps**。实际分辨率和帧率取决于手机浏览器、网络、Windows 解码能力和采集软件选择的格式。
- 可在桌面窗口的「视频编码」中选择 **H.264**、**H.265 / HEVC** 或 **AV1**。切换在下一次共享时生效。「自动」允许手机自行选择可用编码，默认优先使用兼容性较好的 H.264。H.265 和 AV1 需要手机浏览器支持 WebRTC 发送，电脑也要有对应的 Windows 解码器。
- 视频走局域网 WebRTC UDP，从共享内存输出最新的 NV12 帧。程序不录像。选择与发送画面一致的采集规格可避免缩放，竖屏画面会加黑边以保持比例。
- 收到缺包的不完整画面会被丢弃。重传未及时补齐时，控制台会显示「正在恢复画面」，虚拟摄像头短暂保留上一帧，等手机送来新的关键帧再继续。
- 无固定延迟数字。接收链路包含浏览器采集与编码、Wi-Fi、解码、虚拟摄像头取样，以及会议软件自己的处理。电脑控制台显示实际收到的分辨率、估算帧率和视频码率。

## 连不上时

- Windows 上把可信的本地网络设为「专用」。安装程序在「专用」和「域」配置文件内为本地子网添加防火墙规则。**UDP 8444** 用于视频。本地备用配对还使用 **TCP 8080**（证书配置）和 **TCP 8443**（相机网页）。这两个 TCP 端口被占用时仍可使用独立信令服务进行 HTTPS 配对。
- HTTPS 页面必须显示证书受信任。iPhone 安装描述文件以后，还要前往「设置 → 通用 → 关于本机 → 证书信任设置」打开完全信任。核对控制台与配置页的 SHA-256 指纹，只安装来自自己电脑的证书。受管设备可能限制手动安装。如果电脑切换了 IPv4 地址，重新打开 LanCam 并使用新链接。
- Windows 摄像头隐私设置需允许摄像头及桌面应用访问。Windows 11 N 需要系统的 Media Feature Pack。编码显示「解码器不可用」时，可以改用 H.264，或在系统安装所需的 HEVC Video Extensions / AV1 Video Extension 后重启 LanCam。桌面窗口使用 Windows WebView2。WebView2 缺失时控制台会在默认浏览器打开。
- 更新时，先退出 LanCam 并关闭正在使用虚拟摄像头的采集软件。安装版直接运行新版安装程序。绿色版可以把旧目录的 `data` 复制到解压后的新目录，再运行新版里的 **Start LanCam.cmd**。
- 启动时可传入 `-slots 2`、`-slots 8` 或 `-ip 192.168.1.50`。例如退出正在运行的 LanCam 后，在 PowerShell 运行 `& "$env:ProgramFiles\LanCam\LanCam.exe" -slots 2`。命令行 `-h` 显示端口等选项。自定义端口需要对应的防火墙规则。
- 手机端如不再使用，可在系统证书或描述文件设置中移除 LanCam Local CA。安装版的本地 CA 保存在当前用户的应用配置目录，绿色版保存在 `data` 中。

## 从源码构建

安装 Go 1.26.7 或更新版本，打开 Visual Studio 的 **x64 Native Tools Command Prompt**，使用支持 C++20 的 MSVC 和 Windows SDK 10.0.22000 或更新版本。解包 Microsoft.Web.WebView2 SDK NuGet 包到 `.build\webview2-sdk`，或使用 `-WebView2Sdk` 指定解包目录。将 NSIS 的 `makensis.exe` 放入 `PATH`，或用 `-MakeNsis` 指定它的路径。

在包含 `Build.ps1` 的目录执行 `powershell -NoProfile -ExecutionPolicy Bypass -File Build.ps1`。绿色版 ZIP 和安装版 EXE 均生成到 `dist`。

[Build and publish Windows](https://github.com/Keviince/lancam/actions/workflows/publish-windows.yml) 会在拉取请求上测试并打包。推送 `v0.1.0` 这类版本标签会同时创建 Release，带后缀的标签会创建预发行版。也可以手动运行，`version` 留空时只打包，填写已有标签时会从该标签构建并发布。

手机证书信任路径参考 [Apple 支持](https://support.apple.com/en-us/102390)。设备注册基于 [Windows Media Foundation 虚拟摄像头 API](https://learn.microsoft.com/en-us/windows/win32/api/mfvirtualcamera/nf-mfvirtualcamera-mfcreatevirtualcamera)。

package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"embed"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

//go:embed web/*
var assets embed.FS

const (
	defaultSlots = 4
	maxSlots     = 8
)

var distribution = "installed"

type endpoint struct {
	Name string `json:"name"`
	IP   string `json:"ip"`
}

type options struct {
	slots, https, udp, setup  int
	ip                        string
	noBrowser, browser, check bool
	slotsOverride             bool
}

func main() {
	log.SetFlags(0)
	var opts options
	flag.IntVar(&opts.slots, "slots", defaultSlots, "number of virtual cameras (1–8)")
	flag.IntVar(&opts.https, "https", 8443, "phone HTTPS port")
	flag.IntVar(&opts.udp, "udp", 8444, "WebRTC UDP port")
	flag.IntVar(&opts.setup, "setup", 8080, "phone certificate setup HTTP port")
	flag.StringVar(&opts.ip, "ip", "", "advertise only this IPv4 address")
	flag.BoolVar(&opts.noBrowser, "no-browser", false, "do not open a control panel window")
	flag.BoolVar(&opts.browser, "browser", false, "open the control panel in the default browser")
	flag.BoolVar(&opts.check, "check", false, "check the bundled DLL and video decoders")
	flag.Parse()
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "slots" {
			opts.slotsOverride = true
		}
	})
	if err := run(opts); err != nil {
		log.Printf("LanCam: %v", err)
		if !opts.noBrowser && !opts.check {
			showStartupError(err)
		}
		os.Exit(1)
	}
}

func run(opts options) error {
	if opts.slots < 1 || opts.slots > maxSlots {
		return errors.New("虚拟摄像头数量必须在 1 到 8 之间")
	}
	for _, port := range []int{opts.https, opts.udp, opts.setup} {
		if port < 1 || port > 65535 {
			return errors.New("端口必须在 1 到 65535 之间")
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	driver, err := loadCameraDLL(filepath.Dir(exe))
	if err != nil {
		return fmt.Errorf("无法加载 %s：%w", cameraLibrary, err)
	}
	defer driver.dll.Release()
	if opts.check {
		if err := driver.diagnostic(); err != nil {
			return err
		}
		fmt.Printf("%s / Media Foundation H.264: OK\n", cameraLibrary)
		for _, codec := range videoCodecs[1:] {
			if err := driver.checkCodec(codec); err != nil {
				fmt.Println(err)
			} else {
				fmt.Printf("Media Foundation %s: OK\n", codec.name())
			}
		}
		return nil
	}
	if windows.RtlGetVersion().BuildNumber < 22000 {
		return errors.New("本程序需要 Windows 11 或更新版本")
	}
	config, err := configDirectory(exe)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(config, 0700); err != nil {
		return err
	}
	prefs, err := loadPreferences(config)
	if err != nil {
		return fmt.Errorf("无法读取编码设置：%w", err)
	}
	slots, err := loadSlotPreference(config)
	if err != nil {
		return fmt.Errorf("无法读取通道数设置：%w", err)
	}
	if !opts.slotsOverride {
		opts.slots = slots.count
	}
	if err := checkCameraRegistration(opts.slots); err != nil {
		return err
	}
	mutexName, _ := windows.UTF16PtrFromString(`Local\LanCam.DesktopSession`)
	mutex, err := windows.CreateMutex(nil, false, mutexName)
	if mutex != 0 {
		defer windows.CloseHandle(mutex)
	}
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if !opts.noBrowser {
			for attempt := 0; attempt < 20; attempt++ {
				if focusDesktop() {
					return nil
				}
				time.Sleep(100 * time.Millisecond)
			}
		}
		return errors.New("LanCam 已在运行，请使用现有控制台")
	}
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	panel, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer panel.Close()
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: opts.udp})
	if err != nil {
		return fmt.Errorf("无法打开视频传输的 UDP 端口：%w", err)
	}
	defer udp.Close()
	_ = udp.SetReadBuffer(4 << 20)
	endpoints, err := localEndpoints(opts.ip)
	if err != nil {
		return err
	}
	ips := []net.IP{net.IPv4(127, 0, 0, 1)}
	for _, e := range endpoints {
		ips = append(ips, net.ParseIP(e.IP).To4())
	}
	// Keep the registration COM apartment on this thread until app shutdown.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := driver.register(opts.slots); err != nil {
		return fmt.Errorf("虚拟摄像头启动失败。请%s，并检查 Windows 摄像头隐私设置：%w", cameraSetupInstructions(), err)
	}
	defer driver.stop.Call()
	receiver, err := newReceiver(udp, ips, opts.slots, driver)
	if err != nil {
		return err
	}
	defer receiver.closeAll()

	host := panel.Addr().String()
	app := &webApp{
		options: opts, receiver: receiver, endpoints: endpoints,
		panelHost: host, admin: randomToken(), invite: randomToken(), stop: cancel, preferences: prefs, slotPreference: slots,
	}
	app.online = newOnlinePairing(ctx, filepath.Join(config, "online.json"), app.phoneAPI())
	defer app.online.close()
	localServers, err := app.startLocalPairing(config, ips)
	if err != nil {
		app.localPairError = err.Error()
		log.Print(err)
	}
	desktop := newHTTPServer(app.panelRoutes())
	errs := make(chan error, 1)
	go func() { errs <- desktop.Serve(panel) }()

	url := "http://" + host + "/#" + app.admin
	fmt.Printf("LanCam · %d virtual cameras\n%s\nKeep this window open. Press Ctrl+C to stop.\n", opts.slots, url)
	if !opts.noBrowser {
		if opts.browser {
			openBrowser(url)
		} else {
			profile, profileErr := desktopProfileDirectory(config)
			go func() {
				err := profileErr
				if err == nil {
					err = runDesktop(filepath.Dir(exe), url, profile)
				}
				if err != nil {
					log.Print(err)
					openBrowser(url)
					return
				}
				cancel()
			}()
		}
	}
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-errs:
	}
	shutdown, finish := context.WithTimeout(context.Background(), 3*time.Second)
	defer finish()
	for _, server := range append([]*http.Server{desktop}, localServers...) {
		_ = server.Shutdown(shutdown)
		_ = server.Close()
	}
	if errors.Is(serveErr, http.ErrServerClosed) {
		return nil
	}
	return serveErr
}

func configDirectory(exe string) (string, error) {
	if distribution == "portable" {
		return filepath.Join(filepath.Dir(exe), "data"), nil
	}
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "LanCam"), err
}

func desktopProfileDirectory(config string) (string, error) {
	if distribution == "portable" {
		return filepath.Join(config, "WebView2"), nil
	}
	dir, err := os.UserCacheDir()
	return filepath.Join(dir, "LanCam", "WebView2"), err
}

func (a *webApp) startLocalPairing(config string, ips []net.IP) ([]*http.Server, error) {
	phone, err := net.Listen("tcp4", ":"+strconv.Itoa(a.options.https))
	if err != nil {
		return nil, fmt.Errorf("本地备用配对无法打开 TCP %d：%w", a.options.https, err)
	}
	setup, err := net.Listen("tcp4", ":"+strconv.Itoa(a.options.setup))
	if err != nil {
		phone.Close()
		return nil, fmt.Errorf("本地备用配对无法打开 TCP %d：%w", a.options.setup, err)
	}
	cert, root, fingerprint, err := makeTLS(config, ips)
	if err != nil {
		phone.Close()
		setup.Close()
		return nil, fmt.Errorf("本地备用配对无法加载局域网证书：%w", err)
	}
	a.root, a.fingerprint = root, fingerprint
	secure := newHTTPServer(a.phoneRoutes())
	secure.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	bootstrap := newHTTPServer(a.setupRoutes())
	go func() {
		if err := secure.ServeTLS(phone, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("本地备用配对 HTTPS 服务：%v", err)
		}
	}()
	go func() {
		if err := bootstrap.Serve(setup); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("本地备用配对证书服务：%v", err)
		}
	}()
	return []*http.Server{secure, bootstrap}, nil
}

func localEndpoints(only string) ([]endpoint, error) {
	adapters, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var endpoints []endpoint
	for _, adapter := range adapters {
		if adapter.Flags&net.FlagUp == 0 || adapter.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := adapter.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			ip, _, err := net.ParseCIDR(address.String())
			if err == nil && ip.To4() != nil && ip.IsGlobalUnicast() && (only == "" || ip.String() == only) {
				endpoints = append(endpoints, endpoint{Name: adapter.Name, IP: ip.String()})
			}
		}
	}
	slices.SortStableFunc(endpoints, func(a, b endpoint) int {
		rank := func(e endpoint) int {
			ip := net.ParseIP(e.IP).To4()
			if ip[0] == 192 && ip[1] == 168 {
				return 0
			}
			if ip[0] == 10 {
				return 1
			}
			if ip.IsPrivate() {
				return 2
			}
			return 3
		}
		return rank(a) - rank(b)
	})
	if only != "" && len(endpoints) == 0 {
		return nil, fmt.Errorf("找不到已启用的 IPv4 地址 %s", only)
	}
	return endpoints, nil
}

func newHTTPServer(handler http.Handler) *http.Server {
	server := &http.Server{
		Handler: handler, ReadHeaderTimeout: 4 * time.Second, ReadTimeout: 12 * time.Second,
		WriteTimeout: 14 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 12 << 10,
	}
	server.ErrorLog = log.New(os.Stderr, "", 0)
	return server
}

func randomToken() string {
	var data [24]byte
	rand.Read(data[:])
	return base64.RawURLEncoding.EncodeToString(data[:])
}

func openBrowser(url string) {
	verb, _ := windows.UTF16PtrFromString("open")
	target, _ := windows.UTF16PtrFromString(url)
	_ = windows.ShellExecute(0, verb, target, nil, nil, windows.SW_SHOWNORMAL)
}

func showStartupError(err error) {
	message, _ := windows.UTF16PtrFromString(err.Error())
	title, _ := windows.UTF16PtrFromString("LanCam")
	_, _ = windows.MessageBox(0, message, title, windows.MB_OK|windows.MB_ICONERROR)
}

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

type cameraDLL struct {
	dll                                                     *windows.DLL
	start, stop, open, decode, reset, close, check, preview *windows.Proc
}

const cameraLibrary = "LanCamCamera4.dll"

func cameraSetupInstructions() string {
	if distribution == "portable" {
		return "双击绿色版里的 Start LanCam.cmd"
	}
	return "运行 LanCam Windows 安装程序"
}

func checkCameraRegistration(count int) error {
	group := 0x4e
	if distribution == "portable" {
		group = 0x4f
	}
	setup := cameraSetupInstructions()
	for slot := 1; slot <= count; slot++ {
		keyPath := fmt.Sprintf(`SOFTWARE\Classes\CLSID\{6F48DB59-113A-453F-9C6B-8C681B3C%02X%02X}\InprocServer32`, group, slot)
		key, err := registry.OpenKey(registry.LOCAL_MACHINE, keyPath, registry.QUERY_VALUE|registry.WOW64_64KEY)
		if err != nil {
			return fmt.Errorf("摄像头 %02d 尚未注册。请%s：%w", slot, setup, err)
		}
		path, _, readErr := key.GetStringValue("")
		_ = key.Close()
		if readErr != nil {
			return fmt.Errorf("无法读取摄像头 %02d 的注册信息。请%s：%w", slot, setup, readErr)
		}
		if !strings.EqualFold(filepath.Base(path), cameraLibrary) {
			return fmt.Errorf("摄像头 %02d 仍使用旧版组件 %s。请%s", slot, filepath.Base(path), setup)
		}
		if info, err := os.Stat(path); err != nil || info.IsDir() {
			return fmt.Errorf("摄像头 %02d 注册的组件已丢失。请%s", slot, setup)
		}
	}
	return nil
}

func loadCameraDLL(directory string) (*cameraDLL, error) {
	dll, err := windows.LoadDLL(filepath.Join(directory, cameraLibrary))
	if err != nil {
		return nil, err
	}
	driver := &cameraDLL{dll: dll}
	for name, target := range map[string]**windows.Proc{
		"LanCamStart": &driver.start, "LanCamStop": &driver.stop, "LanCamOpenDecoder": &driver.open,
		"LanCamDecode": &driver.decode, "LanCamCloseDecoder": &driver.close, "LanCamCheck": &driver.check,
		"LanCamResetDecoder": &driver.reset, "LanCamReadPreview": &driver.preview,
	} {
		*target, err = dll.FindProc(name)
		if err != nil {
			dll.Release()
			return nil, err
		}
	}
	return driver, nil
}

func (d *cameraDLL) resetDecoder(decoder uintptr) error {
	value, _, _ := d.reset.Call(decoder)
	return hresult("reset H.264 decoder", value)
}

func hresult(operation string, result uintptr) error {
	if int32(result) >= 0 {
		return nil
	}
	return fmt.Errorf("%s: HRESULT 0x%08X", operation, uint32(result))
}

func (d *cameraDLL) register(count int) error {
	value, _, _ := d.start.Call(uintptr(count))
	return hresult("register Windows virtual cameras", value)
}

func (d *cameraDLL) diagnostic() error {
	return d.checkCodec(codecH264)
}

func (d *cameraDLL) checkCodec(codec videoCodec) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	value, _, _ := d.check.Call(codec.nativeID())
	return hresult("Media Foundation "+codec.name()+" decoder", value)
}

func (d *cameraDLL) openDecoder(slot int, codec videoCodec) (uintptr, error) {
	var decoder uintptr
	value, _, _ := d.open.Call(uintptr(slot), codec.nativeID(), uintptr(unsafe.Pointer(&decoder)))
	return decoder, hresult("open "+codec.name()+" decoder", value)
}

func (d *cameraDLL) decodeFrame(decoder uintptr, data []byte, timestamp uint64, orientation uint32) (uint32, uint32, error) {
	var width, height uint32
	value, _, _ := d.decode.Call(decoder, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)),
		uintptr(timestamp), uintptr(orientation), uintptr(unsafe.Pointer(&width)), uintptr(unsafe.Pointer(&height)))
	runtime.KeepAlive(data)
	return width, height, hresult("decode video frame", value)
}

func (d *cameraDLL) readPreview(slot int, frame []byte) (bool, error) {
	value, _, _ := d.preview.Call(uintptr(slot), uintptr(unsafe.Pointer(&frame[0])), uintptr(len(frame)),
		previewWidth, previewHeight)
	runtime.KeepAlive(frame)
	return int32(value) == 0, hresult("read camera preview", value)
}

func runDesktop(dir, url, profile string) error {
	dll, err := windows.LoadDLL(filepath.Join(dir, "LanCamDesktop.dll"))
	if err != nil {
		return err
	}
	defer dll.Release()
	run, err := dll.FindProc("LanCamRunDesktop")
	if err != nil {
		return err
	}
	address, err := windows.UTF16PtrFromString(url)
	if err != nil {
		return err
	}
	folder, err := windows.UTF16PtrFromString(profile)
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	result, _, _ := run.Call(uintptr(unsafe.Pointer(address)), uintptr(unsafe.Pointer(folder)))
	return hresult("打开 Windows 桌面控制台", result)
}

func focusDesktop() bool {
	user32 := windows.NewLazySystemDLL("user32.dll")
	class, _ := windows.UTF16PtrFromString("LanCamDesktopWindow")
	handle, _, _ := user32.NewProc("FindWindowW").Call(uintptr(unsafe.Pointer(class)), 0)
	if handle == 0 {
		return false
	}
	user32.NewProc("ShowWindowAsync").Call(handle, windows.SW_RESTORE)
	user32.NewProc("SetForegroundWindow").Call(handle)
	return true
}

#include <windows.h>
#include <objbase.h>
#include <unknwn.h>
#include <WebView2.h>
#include <wrl.h>
#include <algorithm>
#include <memory>
#include <string>
#include <string_view>

using Microsoft::WRL::Callback;
using Microsoft::WRL::ComPtr;

namespace {

constexpr wchar_t className[] = L"LanCamDesktopWindow";
constexpr UINT initializationFailed = WM_APP + 1;

struct Desktop {
    HWND window = nullptr;
    HRESULT error = S_OK;
    ComPtr<ICoreWebView2Controller> controller;

    void resize() {
        if (!controller || !window) return;
        RECT bounds{};
        GetClientRect(window, &bounds);
        controller->put_Bounds(bounds);
    }

    void fail(HRESULT result) {
        error = result;
        if (window) PostMessageW(window, initializationFailed, 0, 0);
    }
};

LRESULT CALLBACK desktopWindow(HWND window, UINT message, WPARAM wparam, LPARAM lparam) {
    if (message == WM_NCCREATE) {
        const auto* create = reinterpret_cast<const CREATESTRUCTW*>(lparam);
        SetWindowLongPtrW(window, GWLP_USERDATA, reinterpret_cast<LONG_PTR>(create->lpCreateParams));
    }
    auto* desktop = reinterpret_cast<Desktop*>(GetWindowLongPtrW(window, GWLP_USERDATA));
    switch (message) {
    case WM_SIZE:
        if (desktop) desktop->resize();
        return 0;
    case WM_DPICHANGED: {
        const auto* suggested = reinterpret_cast<const RECT*>(lparam);
        SetWindowPos(window, nullptr, suggested->left, suggested->top,
            suggested->right - suggested->left, suggested->bottom - suggested->top, SWP_NOZORDER | SWP_NOACTIVATE);
        return 0;
    }
    case WM_CLOSE:
        if (MessageBoxW(window, L"退出 LanCam 并停止所有相机共享？", L"LanCam",
            MB_OKCANCEL | MB_ICONQUESTION | MB_DEFBUTTON2) == IDOK) DestroyWindow(window);
        return 0;
    case initializationFailed:
        DestroyWindow(window);
        return 0;
    case WM_DESTROY:
        if (desktop) {
            desktop->window = nullptr;
            if (desktop->controller) desktop->controller->Close();
            desktop->controller.Reset();
        }
        PostQuitMessage(0);
        return 0;
    default:
        return DefWindowProcW(window, message, wparam, lparam);
    }
}

HRESULT createDesktop(PCWSTR address, PCWSTR profile) {
    LPWSTR version = nullptr;
    const HRESULT runtime = GetAvailableCoreWebView2BrowserVersionString(nullptr, &version);
    CoTaskMemFree(version);
    if (FAILED(runtime)) return runtime;

    HINSTANCE instance = GetModuleHandleW(nullptr);
    const WNDCLASSW windowClass{0, desktopWindow, 0, 0, instance, LoadIconW(nullptr, IDI_APPLICATION),
        LoadCursorW(nullptr, IDC_ARROW), static_cast<HBRUSH>(GetStockObject(BLACK_BRUSH)), nullptr, className};
    if (!RegisterClassW(&windowClass) && GetLastError() != ERROR_CLASS_ALREADY_EXISTS)
        return HRESULT_FROM_WIN32(GetLastError());

    const auto desktop = std::make_shared<Desktop>();
    const auto dpi = static_cast<int>(GetDpiForSystem());
    RECT workArea{};
    SystemParametersInfoW(SPI_GETWORKAREA, 0, &workArea, 0);
    const int w = std::min(MulDiv(1070, dpi, 96), static_cast<int>(workArea.right - workArea.left));
    const int h = std::min(MulDiv(800, dpi, 96), static_cast<int>(workArea.bottom - workArea.top));
    desktop->window = CreateWindowExW(0, className, L"LanCam · 无线摄像头", WS_OVERLAPPEDWINDOW,
        workArea.left + (workArea.right - workArea.left - w) / 2,
        workArea.top + (workArea.bottom - workArea.top - h) / 2, w, h, nullptr, nullptr, instance, desktop.get());
    if (!desktop->window) return HRESULT_FROM_WIN32(GetLastError());
    const std::wstring url = address;
    const auto originEnd = url.find(L'/', std::wstring(L"http://").size());
    const auto prefix = url.substr(0, originEnd + 1);
    auto created = Callback<ICoreWebView2CreateCoreWebView2EnvironmentCompletedHandler>(
        [desktop, url, prefix](HRESULT result, ICoreWebView2Environment* environment) -> HRESULT {
            if (!desktop->window) return S_OK;
            if (FAILED(result) || !environment) {
                desktop->fail(FAILED(result) ? result : E_FAIL);
                return S_OK;
            }
            auto controllerReady = Callback<ICoreWebView2CreateCoreWebView2ControllerCompletedHandler>(
                [desktop, url, prefix](HRESULT result, ICoreWebView2Controller* controller) -> HRESULT {
                    if (!desktop->window) return S_OK;
                    if (FAILED(result) || !controller) {
                        desktop->fail(FAILED(result) ? result : E_FAIL);
                        return S_OK;
                    }
                    desktop->controller = controller;
                    ComPtr<ICoreWebView2> browser;
                    if (FAILED(controller->get_CoreWebView2(&browser)) || !browser) {
                        desktop->fail(E_FAIL);
                        return S_OK;
                    }
                    ComPtr<ICoreWebView2Settings> settings;
                    if (SUCCEEDED(browser->get_Settings(&settings))) {
                        settings->put_AreDevToolsEnabled(FALSE);
                        settings->put_AreDefaultContextMenusEnabled(FALSE);
                        settings->put_IsStatusBarEnabled(FALSE);
                    }
                    EventRegistrationToken navigation{}, newWindow{};
                    browser->add_NavigationStarting(Callback<ICoreWebView2NavigationStartingEventHandler>(
                        [prefix](ICoreWebView2*, ICoreWebView2NavigationStartingEventArgs* args) -> HRESULT {
                            LPWSTR uri = nullptr;
                            if (SUCCEEDED(args->get_Uri(&uri))) {
                                if (!uri || !std::wstring_view(uri).starts_with(prefix)) args->put_Cancel(TRUE);
                                CoTaskMemFree(uri);
                            }
                            return S_OK;
                        }).Get(), &navigation);
                    browser->add_NewWindowRequested(Callback<ICoreWebView2NewWindowRequestedEventHandler>(
                        [](ICoreWebView2*, ICoreWebView2NewWindowRequestedEventArgs* args) -> HRESULT {
                            return args->put_Handled(TRUE);
                        }).Get(), &newWindow);
                    desktop->resize();
                    auto hr = browser->Navigate(url.c_str());
                    if (FAILED(hr)) desktop->fail(hr);
                    return S_OK;
                });
            auto hr = environment->CreateCoreWebView2Controller(desktop->window, controllerReady.Get());
            if (FAILED(hr)) desktop->fail(hr);
            return S_OK;
        });
    const HRESULT hr = CreateCoreWebView2EnvironmentWithOptions(nullptr, profile, nullptr, created.Get());
    if (FAILED(hr)) {
        DestroyWindow(desktop->window);
        return hr;
    }
    ShowWindow(desktop->window, SW_SHOWNORMAL);
    // First ShowWindow can inherit SW_HIDE or SW_MINIMIZE from the launcher.
    if (!IsWindowVisible(desktop->window) || IsIconic(desktop->window)) {
        ShowWindow(desktop->window, SW_RESTORE);
    }
    MSG message{};
    BOOL status;
    while ((status = GetMessageW(&message, nullptr, 0, 0)) > 0) {
        TranslateMessage(&message);
        DispatchMessageW(&message);
    }
    return status == -1 ? HRESULT_FROM_WIN32(GetLastError()) : desktop->error;
}

} // namespace

extern "C" __declspec(dllexport) HRESULT WINAPI LanCamRunDesktop(PCWSTR address, PCWSTR profile) {
    const auto apartment = CoInitializeEx(nullptr, COINIT_APARTMENTTHREADED);
    if (FAILED(apartment)) return apartment;
    HRESULT result;
    try {
        SetThreadDpiAwarenessContext(DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2);
        result = createDesktop(address, profile);
    } catch (...) {
        result = E_OUTOFMEMORY;
    }
    CoUninitialize();
    return result;
}

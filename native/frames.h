#pragma once

#include <windows.h>
#include <sddl.h>
#include <array>
#include <cstddef>
#include <cstdint>
#include <cstring>

constexpr DWORD maxCameras = 8;
constexpr DWORD maxPixels = 3840 * 2160;
constexpr DWORD maxFrameBytes = maxPixels * 3 / 2;
constexpr DWORD orientationRotationMask = 3;
constexpr DWORD orientationMirror = 1 << 2;
constexpr DWORD orientationMask = orientationRotationMask | orientationMirror;
#ifdef LANCAM_PORTABLE
constexpr wchar_t registrationKey[] = L"SOFTWARE\\LanCamPortable";
constexpr wchar_t frameMappingName[] = L"LanCam.Portable.Frames.v4";
constexpr wchar_t cameraName[] = L"LanCam Portable";
constexpr BYTE cameraClassGroup = 0x4f;
#else
constexpr wchar_t registrationKey[] = L"SOFTWARE\\LanCam";
constexpr wchar_t frameMappingName[] = L"LanCam.Frames.v4";
constexpr wchar_t cameraName[] = L"LanCam";
constexpr BYTE cameraClassGroup = 0x4e;
#endif

inline GUID CameraClass(DWORD slot) {
    return {0x6f48db59, 0x113a, 0x453f, {0x9c, 0x6b, 0x8c, 0x68, 0x1b, 0x3c, cameraClassGroup, static_cast<BYTE>(slot)}};
}

struct alignas(64) FrameBank {
    volatile LONG serial;
    DWORD width;
    DWORD height;
    ULONGLONG tick;
    DWORD orientation;
    BYTE reserved[36];
    BYTE pixels[maxFrameBytes];
};

struct SharedFrames {
    volatile LONG current;
    BYTE reserved[60];
    FrameBank banks[2];
};

inline bool ValidSize(DWORD width, DWORD height) {
    return width >= 2 && height >= 2 && width <= 3840 && height <= 3840 &&
        width % 2 == 0 && height % 2 == 0 && width * height <= maxPixels;
}

class FrameMapping {
public:
    FrameMapping() = default;
    FrameMapping(const FrameMapping&) = delete;
    FrameMapping& operator=(const FrameMapping&) = delete;
    ~FrameMapping() { close(); }

    HRESULT open(DWORD slot, bool global, bool create, bool writable) {
        close();
        wchar_t name[80];
        swprintf_s(name, L"%s\\%s.%02u", global ? L"Global" : L"Local", frameMappingName, slot);
        const DWORD access = writable ? FILE_MAP_WRITE : FILE_MAP_READ;
        if (create) {
            wchar_t sid[192]{};
            DWORD bytes = sizeof(sid);
            const bool installed = RegGetValueW(HKEY_LOCAL_MACHINE, registrationKey, L"PublisherSid",
                RRF_RT_REG_SZ | RRF_SUBKEY_WOW6464KEY, nullptr, sid, &bytes) == ERROR_SUCCESS;
            wchar_t acl[320];
            swprintf_s(acl, L"D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;LS)(A;;GRGW;;;%s)",
                installed ? sid : L"OW");
            PSECURITY_DESCRIPTOR descriptor = nullptr;
            if (!ConvertStringSecurityDescriptorToSecurityDescriptorW(acl, SDDL_REVISION_1, &descriptor, nullptr))
                return HRESULT_FROM_WIN32(GetLastError());
            SECURITY_ATTRIBUTES attrs{sizeof(attrs), descriptor, FALSE};
            handle_ = CreateFileMappingW(INVALID_HANDLE_VALUE, &attrs, PAGE_READWRITE, 0, sizeof(SharedFrames), name);
            const DWORD error = GetLastError();
            LocalFree(descriptor);
            if (!handle_ && error != ERROR_ACCESS_DENIED) return HRESULT_FROM_WIN32(error);
        }
        if (!handle_) handle_ = OpenFileMappingW(access, FALSE, name);
        if (!handle_) return HRESULT_FROM_WIN32(GetLastError());
        data = static_cast<SharedFrames*>(MapViewOfFile(handle_, access, 0, 0, sizeof(SharedFrames)));
        if (!data) {
            const HRESULT hr = HRESULT_FROM_WIN32(GetLastError());
            close();
            return hr;
        }
        return S_OK;
    }

    void close() {
        if (data) UnmapViewOfFile(data);
        if (handle_) CloseHandle(handle_);
        data = nullptr;
        handle_ = nullptr;
    }
    SharedFrames* data = nullptr;

private:
    HANDLE handle_ = nullptr;
};

inline void ClearFrames(SharedFrames* frames) {
    if (!frames) return;
    for (auto& bank : frames->banks) {
        const LONG serial = bank.serial & ~1;
        InterlockedExchange(&bank.serial, serial + 1);
        bank.tick = 0;
        InterlockedExchange(&bank.serial, serial + 2);
    }
}

inline void PublishFrame(SharedFrames* frames, const BYTE* y, const BYTE* uv, DWORD stride,
    DWORD w, DWORD h, DWORD orientation) {
    if (!frames) return;
    const LONG next = (frames->current & 1) ^ 1;
    auto& bank = frames->banks[next];
    const LONG serial = bank.serial & ~1;
    InterlockedExchange(&bank.serial, serial + 1);
    bank.width = w;
    bank.height = h;
    bank.orientation = orientation;
    if (stride == w) {
        memcpy(bank.pixels, y, size_t(w) * h);
        memcpy(bank.pixels + size_t(w) * h, uv, size_t(w) * h / 2);
    } else {
        for (DWORD row = 0; row < h; ++row) {
            memcpy(bank.pixels + size_t(row) * w, y + size_t(row) * stride, w);
        }
        for (DWORD row = 0; row < h / 2; ++row) {
            memcpy(bank.pixels + size_t(h + row) * w, uv + size_t(row) * stride, w);
        }
    }
    bank.tick = GetTickCount64();
    InterlockedExchange(&bank.serial, serial + 2);
    InterlockedExchange(&frames->current, next);
}

class FrameReader {
public:
    void draw(DWORD slot, BYTE* out, DWORD width, DWORD height, DWORD stride) {
        const auto now = GetTickCount64();
        if (now >= nextConnect_) {
            nextConnect_ = now + 500;
            if (!global_.data) global_.open(slot, true, true, false);
            if (!global_.data && !local_.data) local_.open(slot, false, false, false);
        }
        const auto* frames = global_.data ? global_.data : local_.data;
        if (!drawLatest(frames, out, width, height, stride)) black(out, height, stride);
    }

    static bool drawLatest(const SharedFrames* frames, BYTE* out, DWORD width, DWORD height, DWORD stride) {
        if (frames) {
            const auto now = GetTickCount64();
            for (int attempt = 0; attempt < 2; ++attempt) {
                const auto& bank = frames->banks[frames->current & 1];
                const LONG serial = bank.serial;
                if (serial & 1) continue;
                MemoryBarrier();
                const auto tick = bank.tick;
                const DWORD w = bank.width, h = bank.height;
                const DWORD orientation = bank.orientation & orientationMask;
                if (!tick || now - (now < tick ? now : tick) > 1800 || !ValidSize(w, h)) break;
                if (!orientation && w == width && h == height) {
                    if (stride == width) {
                        memcpy(out, bank.pixels, size_t(width) * height * 3 / 2);
                    } else {
                        for (DWORD row = 0; row < height * 3 / 2; ++row)
                            memcpy(out + size_t(row) * stride, bank.pixels + size_t(row) * width, width);
                    }
                } else {
                    fit(out, width, height, stride, bank.pixels, w, h, orientation);
                }
                MemoryBarrier();
                if (serial == bank.serial) return true;
            }
        }
        return false;
    }

private:
    static void black(BYTE* out, DWORD height, DWORD stride) {
        memset(out, 16, size_t(height) * stride);
        memset(out + size_t(height) * stride, 128, size_t(height) * stride / 2);
    }

    struct Axes {
        const BYTE* origin;
        DWORD width, height;
        std::ptrdiff_t across, down;
    };

    static Axes planeAxes(const BYTE* in, DWORD width, DWORD height, DWORD channels, DWORD orientation) {
        const auto pixel = static_cast<std::ptrdiff_t>(channels);
        const auto pitch = pixel * width;
        Axes axes{in, width, height, pixel, pitch};
        switch (orientation & orientationRotationMask) {
        case 1: // Clockwise 90°
            axes = {in + pitch * (height - 1), height, width, -pitch, pixel};
            break;
        case 2:
            axes = {in + pitch * (height - 1) + pixel * (width - 1), width, height, -pixel, -pitch};
            break;
        case 3: // Clockwise 270°
            axes = {in + pixel * (width - 1), height, width, pitch, -pixel};
            break;
        }
        if (orientation & orientationMirror) {
            axes.origin += axes.across * (axes.width - 1);
            axes.across = -axes.across;
        }
        return axes;
    }

    // Rotate, mirror and scale in one pass. NV12 chroma travels as UV pairs.
    template<DWORD channels>
    static void scalePlane(BYTE* out, DWORD ow, DWORD oh, DWORD stride, const Axes& in) {
        if (ow == in.width && oh == in.height) {
            for (DWORD row = 0; row < oh; ++row) {
                const BYTE* line = in.origin + in.down * row;
                for (DWORD col = 0; col < ow; ++col) {
                    memcpy(out + col * channels, line + in.across * col, channels);
                }
                out += stride;
            }
            return;
        }
        const DWORD xStep = ((in.width - 1) << 16) / (ow - 1);
        const DWORD yStep = ((in.height - 1) << 16) / (oh - 1);
        for (DWORD row = 0, sy = 0; row < oh; ++row, sy += yStep) {
            const DWORD iy = sy >> 16, fy = (sy >> 8) & 255;
            const BYTE* top = in.origin + iy * in.down;
            const BYTE* bottom = top + (iy + 1 < in.height ? in.down : 0);
            for (DWORD col = 0, sx = 0; col < ow; ++col, sx += xStep) {
                const DWORD ix = sx >> 16, fx = (sx >> 8) & 255;
                const auto left = ix * in.across, right = left + (ix + 1 < in.width ? in.across : 0);
                for (DWORD c = 0; c < channels; ++c) {
                    const DWORD a = top[left + c] * (256 - fx) + top[right + c] * fx;
                    const DWORD b = bottom[left + c] * (256 - fx) + bottom[right + c] * fx;
                    out[col * channels + c] = static_cast<BYTE>((a * (256 - fy) + b * fy + 32768) >> 16);
                }
            }
            out += stride;
        }
    }

    static void fit(BYTE* out, DWORD width, DWORD height, DWORD stride,
        const BYTE* in, DWORD iw, DWORD ih, DWORD orientation) {
        const auto luma = planeAxes(in, iw, ih, 1, orientation);
        DWORD w = width, h = height;
        if (width * luma.height > height * luma.width) w = (height * luma.width / luma.height) & ~1u;
        else h = (width * luma.height / luma.width) & ~1u;
        if (w != width || h != height || stride != width) black(out, height, stride);
        if (w < 4 || h < 4) return;
        const DWORD x = ((width - w) / 2) & ~1u, y = ((height - h) / 2) & ~1u;
        const auto chroma = planeAxes(in + size_t(iw) * ih, iw / 2, ih / 2, 2, orientation);
        scalePlane<1>(out + size_t(y) * stride + x, w, h, stride, luma);
        scalePlane<2>(out + size_t(height + y / 2) * stride + x, w / 2, h / 2, stride, chroma);
    }

    FrameMapping global_, local_;
    ULONGLONG nextConnect_ = 0;
};

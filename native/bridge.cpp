#include "frames.h"
#include <mfapi.h>
#include <mferror.h>
#include <mftransform.h>
#include <mfvirtualcamera.h>
#include <codecapi.h>
#include <icodecapi.h>
#include <wrl/client.h>
#include <memory>
#include <vector>

using Microsoft::WRL::ComPtr;

#define CHECK_HR(expr) do { const HRESULT checkResult = (expr); if (FAILED(checkResult)) return checkResult; } while (false)

namespace {

constexpr CLSID h264DecoderClass = {0x62ce7e72, 0x4c71, 0x4d20, {0xb1, 0x5d, 0x45, 0x28, 0x31, 0xa8, 0x7d, 0x9d}};
std::array<ComPtr<IMFVirtualCamera>, maxCameras> cameras;
bool cameraApartment = false;
bool cameraMF = false;

struct Decoder {
    Decoder(DWORD slot, DWORD codec) : slot(slot), codec(codec) {}
    ~Decoder() {
        ClearFrames(local.data);
        ClearFrames(global.data);
        if (mft) mft->ProcessMessage(MFT_MESSAGE_NOTIFY_END_STREAMING, 0);
        mft.Reset();
        if (mf) MFShutdown();
        if (apartment) CoUninitialize();
    }

    HRESULT init(bool useFrames) {
        CHECK_HR(CoInitializeEx(nullptr, COINIT_MULTITHREADED));
        apartment = true;
        CHECK_HR(MFStartup(MF_VERSION, MFSTARTUP_FULL));
        mf = true;
        const GUID& subtype = codec == 1 ? MFVideoFormat_H264 : (codec == 2 ? MFVideoFormat_HEVC : MFVideoFormat_AV1);
        CHECK_HR(createTransform(subtype));
        ComPtr<IMFAttributes> attr;
        if (SUCCEEDED(mft->GetAttributes(&attr))) {
            attr->SetUINT32(MF_LOW_LATENCY, TRUE);
            attr->SetUINT32(MF_DISABLE_FRAME_CORRUPTION_INFO, FALSE);
        }
        ComPtr<ICodecAPI> codecAPI;
        if (SUCCEEDED(mft.As(&codecAPI))) {
            VARIANT value{};
            value.vt = VT_BOOL;
            value.boolVal = VARIANT_TRUE;
            codecAPI->SetValue(&CODECAPI_AVLowLatencyMode, &value);
        }
        ComPtr<IMFMediaType> input;
        CHECK_HR(MFCreateMediaType(&input));
        CHECK_HR(input->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video));
        CHECK_HR(input->SetGUID(MF_MT_SUBTYPE, subtype));
        if (codec != 1) CHECK_HR(MFSetAttributeSize(input.Get(), MF_MT_FRAME_SIZE, 1920, 1080));
        if (codec == 2) CHECK_HR(input->SetUINT32(MF_MT_MPEG2_PROFILE, eAVEncH265VProfile_Main_420_8));
        CHECK_HR(mft->SetInputType(0, input.Get(), 0));
        CHECK_HR(setOutput());
        CHECK_HR(mft->ProcessMessage(MFT_MESSAGE_NOTIFY_BEGIN_STREAMING, 0));
        CHECK_HR(mft->ProcessMessage(MFT_MESSAGE_NOTIFY_START_OF_STREAM, 0));
        if (useFrames) {
            CHECK_HR(local.open(slot, false, true, true));
            ClearFrames(local.data);
        }
        return S_OK;
    }

    HRESULT createTransform(const GUID& subtype) {
        if (codec == 1) {
            return CoCreateInstance(h264DecoderClass, nullptr, CLSCTX_INPROC_SERVER, IID_PPV_ARGS(&mft));
        }
        const MFT_REGISTER_TYPE_INFO input{MFMediaType_Video, subtype};
        IMFActivate** candidates = nullptr;
        UINT32 count = 0;
        CHECK_HR(MFTEnumEx(MFT_CATEGORY_VIDEO_DECODER,
            MFT_ENUM_FLAG_SYNCMFT | MFT_ENUM_FLAG_LOCALMFT | MFT_ENUM_FLAG_SORTANDFILTER,
            &input, nullptr, &candidates, &count));
        HRESULT result = MF_E_TOPO_CODEC_NOT_FOUND;
        for (UINT32 index = 0; index < count; ++index) {
            if (!mft) {
                result = candidates[index]->ActivateObject(IID_PPV_ARGS(&mft));
                if (SUCCEEDED(result) && !mft) result = E_FAIL;
            }
            candidates[index]->Release();
        }
        CoTaskMemFree(candidates);
        return result;
    }

    HRESULT setOutput() {
        for (DWORD index = 0; ; ++index) {
            ComPtr<IMFMediaType> type;
            CHECK_HR(mft->GetOutputAvailableType(0, index, &type));
            GUID format{};
            if (FAILED(type->GetGUID(MF_MT_SUBTYPE, &format)) || format != MFVideoFormat_NV12) continue;
            CHECK_HR(mft->SetOutputType(0, type.Get(), 0));
            width = height = 0;
            MFGetAttributeSize(type.Get(), MF_MT_FRAME_SIZE, &width, &height);
            croppedWidth = width;
            croppedHeight = height;
            MFVideoArea aperture{};
            if (SUCCEEDED(type->GetBlob(MF_MT_MINIMUM_DISPLAY_APERTURE, reinterpret_cast<BYTE*>(&aperture),
                sizeof(aperture), nullptr)) && aperture.OffsetX.value == 0 && aperture.OffsetY.value == 0 &&
                aperture.Area.cx > 0 && aperture.Area.cy > 0 &&
                DWORD(aperture.Area.cx) <= width && DWORD(aperture.Area.cy) <= height) {
                croppedWidth = aperture.Area.cx;
                croppedHeight = aperture.Area.cy;
            }
            if (width == 1920 && height == 1088 && croppedHeight == 1088) croppedHeight = 1080;
            if (height == 1920 && width == 1088 && croppedWidth == 1088) croppedWidth = 1080;
            return mft->GetOutputStreamInfo(0, &outputInfo);
        }
    }

    HRESULT decode(const BYTE* data, DWORD size, LONGLONG time, DWORD orientation, DWORD* outWidth, DWORD* outHeight) {
        ComPtr<IMFMediaBuffer> buffer;
        CHECK_HR(MFCreateMemoryBuffer(size, &buffer));
        BYTE* dst = nullptr;
        CHECK_HR(buffer->Lock(&dst, nullptr, nullptr));
        memcpy(dst, data, size);
        CHECK_HR(buffer->Unlock());
        CHECK_HR(buffer->SetCurrentLength(size));
        ComPtr<IMFSample> sample;
        CHECK_HR(MFCreateSample(&sample));
        CHECK_HR(sample->AddBuffer(buffer.Get()));
        CHECK_HR(sample->SetSampleTime(time));
        if (discontinuity) CHECK_HR(sample->SetUINT32(MFSampleExtension_Discontinuity, TRUE));
        auto hr = mft->ProcessInput(0, sample.Get(), 0);
        if (hr == MF_E_NOTACCEPTING) {
            CHECK_HR(drain(outWidth, outHeight));
            hr = mft->ProcessInput(0, sample.Get(), 0);
        }
        CHECK_HR(hr);
        transforms[nextTransform++ % transforms.size()] = {time, orientation & orientationMask};
        if (transformCount < transforms.size()) ++transformCount;
        discontinuity = false;
        return drain(outWidth, outHeight);
    }

    HRESULT reset() {
        CHECK_HR(mft->ProcessMessage(MFT_MESSAGE_COMMAND_FLUSH, 0));
        CHECK_HR(mft->ProcessMessage(MFT_MESSAGE_NOTIFY_START_OF_STREAM, 0));
        transformCount = 0;
        nextTransform = 0;
        discontinuity = true;
        return S_OK;
    }

    HRESULT drain(DWORD* outWidth, DWORD* outHeight) {
        // One access unit usually produces one output. The cap bounds work on malformed bitstreams.
        for (int attempt = 0; attempt < 12; ++attempt) {
            ComPtr<IMFSample> allocated;
            if (!(outputInfo.dwFlags & (MFT_OUTPUT_STREAM_PROVIDES_SAMPLES | MFT_OUTPUT_STREAM_CAN_PROVIDE_SAMPLES))) {
                ComPtr<IMFMediaBuffer> buffer;
                CHECK_HR(MFCreateAlignedMemoryBuffer(outputInfo.cbSize,
                    outputInfo.cbAlignment ? outputInfo.cbAlignment - 1 : 0, &buffer));
                CHECK_HR(MFCreateSample(&allocated));
                CHECK_HR(allocated->AddBuffer(buffer.Get()));
            }
            MFT_OUTPUT_DATA_BUFFER output{};
            output.pSample = allocated.Get();
            DWORD status = 0;
            HRESULT hr = mft->ProcessOutput(0, 1, &output, &status);
            if (output.pEvents) output.pEvents->Release();
            ComPtr<IMFSample> provided;
            if (output.pSample != allocated.Get()) provided.Attach(output.pSample);
            if (hr == MF_E_TRANSFORM_NEED_MORE_INPUT) return S_OK;
            if (hr == MF_E_TRANSFORM_STREAM_CHANGE) {
                CHECK_HR(setOutput());
                continue;
            }
            CHECK_HR(hr);
            if (output.pSample) {
                UINT32 damaged = 0;
                if (SUCCEEDED(output.pSample->GetUINT32(MFSampleExtension_FrameCorruption, &damaged)) && damaged) {
                    return HRESULT_FROM_WIN32(ERROR_CRC);
                }
                const DWORD orientation = orientationFor(output.pSample);
                CHECK_HR(publish(output.pSample, orientation));
                *outWidth = orientation & 1 ? croppedHeight : croppedWidth;
                *outHeight = orientation & 1 ? croppedWidth : croppedHeight;
            }
        }
        return S_OK;
    }

    DWORD orientationFor(IMFSample* sample) const {
        if (!transformCount) return 0;
        LONGLONG time = 0;
        if (SUCCEEDED(sample->GetSampleTime(&time))) {
            for (size_t i = 0; i < transformCount; ++i) {
                const auto& transform = transforms[(nextTransform - i - 1) % transforms.size()];
                if (transform.time == time) return transform.orientation;
            }
        }
        return transforms[(nextTransform - 1) % transforms.size()].orientation;
    }

    HRESULT publish(IMFSample* sample, DWORD orientation) {
        if (!ValidSize(croppedWidth, croppedHeight)) return MF_E_INVALIDMEDIATYPE;
        ComPtr<IMFMediaBuffer> buffer;
        CHECK_HR(sample->GetBufferByIndex(0, &buffer));
        const auto now = GetTickCount64();
        if (!global.data && now >= nextConnect) {
            nextConnect = now + 250;
            global.open(slot, true, false, true);
        }
        auto publishPlanes = [&](const BYTE* data, LONG pitch, size_t available) -> HRESULT {
            if (pitch <= 0 || DWORD(pitch) < width || size_t(pitch) * height * 3 / 2 > available)
                return MF_E_INVALIDMEDIATYPE;
            const BYTE* uv = data + size_t(pitch) * height;
            PublishFrame(local.data, data, uv, pitch, croppedWidth, croppedHeight, orientation);
            PublishFrame(global.data, data, uv, pitch, croppedWidth, croppedHeight, orientation);
            return S_OK;
        };
        ComPtr<IMF2DBuffer2> twoD;
        if (SUCCEEDED(buffer.As(&twoD))) {
            BYTE *data = nullptr, *base = nullptr;
            LONG pitch = 0;
            DWORD length = 0;
            CHECK_HR(twoD->Lock2DSize(MF2DBuffer_LockFlags_Read, &data, &pitch, &base, &length));
            const bool exactLayout = data >= base && size_t(data - base) <= length && pitch > 0 &&
                length - size_t(data - base) == size_t(pitch) * height * 3 / 2;
            if (exactLayout) {
                auto hr = publishPlanes(data, pitch, length - (data - base));
                twoD->Unlock2D();
                return hr;
            }
            CHECK_HR(twoD->Unlock2D());
        }
        ComPtr<IMF2DBuffer> older2D;
        if (SUCCEEDED(buffer.As(&older2D))) {
            // A surface can have extra rows between Y and UV. Let the buffer
            // normalize its own layout before interpreting those planes.
            DWORD bytes = 0;
            CHECK_HR(older2D->GetContiguousLength(&bytes));
            if (bytes != size_t(width) * height * 3 / 2) return MF_E_INVALIDMEDIATYPE;
            try { contiguous.resize(bytes); }
            catch (...) { return E_OUTOFMEMORY; }
            CHECK_HR(older2D->ContiguousCopyTo(contiguous.data(), bytes));
            return publishPlanes(contiguous.data(), static_cast<LONG>(width), bytes);
        }
        BYTE* data = nullptr;
        DWORD length = 0;
        CHECK_HR(buffer->Lock(&data, nullptr, &length));
        auto hr = publishPlanes(data, static_cast<LONG>(width), length);
        buffer->Unlock();
        return hr;
    }

    DWORD slot;
    DWORD codec;
    bool apartment = false;
    bool mf = false;
    bool discontinuity = false;
    ComPtr<IMFTransform> mft;
    MFT_OUTPUT_STREAM_INFO outputInfo{};
    UINT32 width = 0, height = 0, croppedWidth = 0, croppedHeight = 0;
    ULONGLONG nextConnect = 0;
    FrameMapping local, global;
    std::vector<BYTE> contiguous;
    struct Transform { LONGLONG time; DWORD orientation; };
    std::array<Transform, 64> transforms{};
    size_t nextTransform = 0, transformCount = 0;
};

} // namespace

extern "C" __declspec(dllexport) void LanCamStop() {
    for (auto& camera : cameras) {
        if (camera) camera->Shutdown();
        camera.Reset();
    }
    if (cameraMF) MFShutdown();
    if (cameraApartment) CoUninitialize();
    cameraMF = cameraApartment = false;
}

extern "C" __declspec(dllexport) HRESULT LanCamStart(DWORD count) {
    if (count < 1 || count > maxCameras || cameraMF) return E_INVALIDARG;
    DWORD bytes = 0;
    const auto registered = RegGetValueW(HKEY_LOCAL_MACHINE, registrationKey, L"PublisherSid",
        RRF_RT_REG_SZ | RRF_SUBKEY_WOW6464KEY, nullptr, nullptr, &bytes);
    if (registered != ERROR_SUCCESS) return HRESULT_FROM_WIN32(registered);
    CHECK_HR(CoInitializeEx(nullptr, COINIT_MULTITHREADED));
    cameraApartment = true;
    HRESULT hr = MFStartup(MF_VERSION, MFSTARTUP_FULL);
    if (SUCCEEDED(hr)) {
        cameraMF = true;
        for (DWORD slot = 1; slot <= count && SUCCEEDED(hr); ++slot) {
            wchar_t name[32], source[40];
            swprintf_s(name, L"%s %02u", cameraName, slot);
            StringFromGUID2(CameraClass(slot), source, ARRAYSIZE(source));
            auto& camera = cameras[slot-1];
            hr = MFCreateVirtualCamera(MFVirtualCameraType_SoftwareCameraSource, MFVirtualCameraLifetime_Session,
                MFVirtualCameraAccess_CurrentUser, name, source, nullptr, 0, &camera);
            if (SUCCEEDED(hr)) hr = camera->Start(nullptr);
        }
    }
    if (FAILED(hr)) LanCamStop();
    return hr;
}

extern "C" __declspec(dllexport) HRESULT LanCamCheck(DWORD codec) {
    if (codec < 1 || codec > 3) return E_INVALIDARG;
    Decoder decoder(0, codec);
    return decoder.init(false);
}

extern "C" __declspec(dllexport) HRESULT LanCamOpenDecoder(DWORD slot, DWORD codec, void** result) {
    if (!result || slot < 1 || slot > maxCameras || codec < 1 || codec > 3) return E_INVALIDARG;
    *result = nullptr;
    std::unique_ptr<Decoder> decoder(new (std::nothrow) Decoder(slot, codec));
    if (!decoder) return E_OUTOFMEMORY;
    CHECK_HR(decoder->init(true));
    *result = decoder.release();
    return S_OK;
}

extern "C" __declspec(dllexport) HRESULT LanCamDecode(void* decoder, const BYTE* data, DWORD size,
    ULONGLONG time, DWORD orientation, DWORD* width, DWORD* height) {
    if (!decoder || !data || !size || !width || !height) return E_INVALIDARG;
    *width = *height = 0;
    return static_cast<Decoder*>(decoder)->decode(data, size, time, orientation, width, height);
}

extern "C" __declspec(dllexport) HRESULT LanCamResetDecoder(void* decoder) {
    if (!decoder) return E_INVALIDARG;
    return static_cast<Decoder*>(decoder)->reset();
}

extern "C" __declspec(dllexport) HRESULT LanCamReadPreview(DWORD slot, BYTE* out, DWORD bytes,
    DWORD width, DWORD height) {
    if (!out || slot < 1 || slot > maxCameras || width > 640 || height > 360 ||
        !ValidSize(width, height) || bytes < width * height * 3 / 2) return E_INVALIDARG;
    FrameMapping local;
    if (FAILED(local.open(slot, false, false, false))) return S_FALSE;
    return FrameReader::drawLatest(local.data, out, width, height, width) ? S_OK : S_FALSE;
}

extern "C" __declspec(dllexport) void LanCamCloseDecoder(void* decoder) {
    delete static_cast<Decoder*>(decoder);
}

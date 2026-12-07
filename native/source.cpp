#include "frames.h"
#include <mfapi.h>
#include <mfidl.h>
#include <mferror.h>
#include <ks.h>
#include <ksmedia.h>
#include <ksproxy.h>
#include <wrl/client.h>
#include <atomic>
#include <chrono>
#include <condition_variable>
#include <memory>
#include <mutex>
#include <thread>

using Microsoft::WRL::ComPtr;
using Clock = std::chrono::steady_clock;

#define CHECK_HR(expr) do { const HRESULT checkResult = (expr); if (FAILED(checkResult)) return checkResult; } while (false)

namespace {

std::atomic<long> moduleRefs{0};
struct ModuleObject {
    ModuleObject() { ++moduleRefs; }
    ~ModuleObject() { --moduleRefs; }
};

struct Format { UINT32 width, height, fps; };
constexpr Format formats[] = {
    {1920, 1080, 30}, {1280, 720, 30}, {1920, 1080, 60}, {1280, 720, 60}, {640, 480, 30},
    {2560, 1440, 30}, {2560, 1440, 60}, {3840, 2160, 30}, {3840, 2160, 60},
};

HRESULT makeMediaType(Format format, IMFMediaType** result) {
    ComPtr<IMFMediaType> type;
    CHECK_HR(MFCreateMediaType(&type));
    CHECK_HR(type->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video));
    CHECK_HR(type->SetGUID(MF_MT_SUBTYPE, MFVideoFormat_NV12));
    CHECK_HR(type->SetUINT32(MF_MT_INTERLACE_MODE, MFVideoInterlace_Progressive));
    CHECK_HR(type->SetUINT32(MF_MT_FIXED_SIZE_SAMPLES, TRUE));
    CHECK_HR(type->SetUINT32(MF_MT_ALL_SAMPLES_INDEPENDENT, TRUE));
    CHECK_HR(type->SetUINT32(MF_MT_SAMPLE_SIZE, format.width * format.height * 3 / 2));
    CHECK_HR(type->SetUINT32(MF_MT_DEFAULT_STRIDE, format.width));
    CHECK_HR(type->SetUINT32(MF_MT_VIDEO_NOMINAL_RANGE, MFNominalRange_16_235));
    CHECK_HR(type->SetUINT32(MF_MT_YUV_MATRIX, MFVideoTransferMatrix_BT709));
    const auto bitrate = uint64_t(format.width) * format.height * format.fps * 12;
    CHECK_HR(type->SetUINT32(MF_MT_AVG_BITRATE, static_cast<UINT32>(bitrate <= UINT32_MAX ? bitrate : UINT32_MAX)));
    CHECK_HR(MFSetAttributeSize(type.Get(), MF_MT_FRAME_SIZE, format.width, format.height));
    CHECK_HR(MFSetAttributeRatio(type.Get(), MF_MT_PIXEL_ASPECT_RATIO, 1, 1));
    CHECK_HR(MFSetAttributeRatio(type.Get(), MF_MT_FRAME_RATE, format.fps, 1));
    CHECK_HR(MFSetAttributeRatio(type.Get(), MF_MT_FRAME_RATE_RANGE_MIN, format.fps, 1));
    CHECK_HR(MFSetAttributeRatio(type.Get(), MF_MT_FRAME_RATE_RANGE_MAX, format.fps, 1));
    *result = type.Detach();
    return S_OK;
}

struct SourceLink {
    std::mutex mutex;
    IMFMediaSource* parent = nullptr;
};

class Stream final : public IMFMediaStream2, private ModuleObject {
public:
    Stream(DWORD slot, const std::shared_ptr<SourceLink>& parent) : slot_(slot), parent_(parent) {}
    ~Stream() { shutdown(); }

    HRESULT initialize() {
        CHECK_HR(MFCreateEventQueue(&events_));
        ComPtr<IMFMediaType> types[ARRAYSIZE(formats)];
        IMFMediaType* raw[ARRAYSIZE(formats)]{};
        for (size_t i = 0; i < ARRAYSIZE(formats); ++i) {
            CHECK_HR(makeMediaType(formats[i], &types[i]));
            raw[i] = types[i].Get();
        }
        CHECK_HR(MFCreateStreamDescriptor(0, ARRAYSIZE(raw), raw, &descriptor_));
        ComPtr<IMFMediaTypeHandler> handler;
        CHECK_HR(descriptor_->GetMediaTypeHandler(&handler));
        CHECK_HR(handler->SetCurrentMediaType(raw[0]));
        CHECK_HR(MFCreateAttributes(&attributes_, 4));
        CHECK_HR(attributes_->SetGUID(MF_DEVICESTREAM_STREAM_CATEGORY, PINNAME_VIDEO_CAPTURE));
        CHECK_HR(attributes_->SetUINT32(MF_DEVICESTREAM_STREAM_ID, 0));
        CHECK_HR(attributes_->SetUINT32(MF_DEVICESTREAM_ATTRIBUTE_FRAMESOURCE_TYPES, 1)); // Color
        return attributes_->SetUINT32(MF_DEVICESTREAM_FRAMESERVER_SHARED, TRUE);
    }

    STDMETHODIMP QueryInterface(REFIID iid, void** out) override {
        if (!out) return E_POINTER;
        *out = nullptr;
        if (iid == __uuidof(IUnknown) || iid == __uuidof(IMFMediaEventGenerator) ||
            iid == __uuidof(IMFMediaStream) || iid == __uuidof(IMFMediaStream2)) {
            *out = static_cast<IMFMediaStream2*>(this);
            AddRef();
            return S_OK;
        }
        return E_NOINTERFACE;
    }
    STDMETHODIMP_(ULONG) AddRef() override { return ++refs_; }
    STDMETHODIMP_(ULONG) Release() override {
        const auto refs = --refs_;
        if (!refs) delete this;
        return refs;
    }
    STDMETHODIMP GetEvent(DWORD flags, IMFMediaEvent** event) override { return events_->GetEvent(flags, event); }
    STDMETHODIMP BeginGetEvent(IMFAsyncCallback* cb, IUnknown* state) override { return events_->BeginGetEvent(cb, state); }
    STDMETHODIMP EndGetEvent(IMFAsyncResult* result, IMFMediaEvent** event) override { return events_->EndGetEvent(result, event); }
    STDMETHODIMP QueueEvent(MediaEventType type, REFGUID extended, HRESULT status, const PROPVARIANT* value) override {
        return events_->QueueEventParamVar(type, extended, status, value);
    }
    STDMETHODIMP GetMediaSource(IMFMediaSource** result) override {
        if (!result) return E_POINTER;
        std::lock_guard lock(parent_->mutex);
        *result = parent_->parent;
        if (!*result) return MF_E_SHUTDOWN;
        (*result)->AddRef();
        return S_OK;
    }
    STDMETHODIMP GetStreamDescriptor(IMFStreamDescriptor** result) override {
        return descriptor_.CopyTo(result);
    }
    STDMETHODIMP RequestSample(IUnknown* token) override {
        std::lock_guard lock(mutex_);
        if (closed_) return MF_E_SHUTDOWN;
        if (state_ == MF_STREAM_STATE_STOPPED) return MF_E_MEDIA_SOURCE_WRONGSTATE;
        if (count_ == tokens_.size()) return MF_E_NOTACCEPTING;
        tokens_[(head_ + count_) % tokens_.size()] = token;
        ++count_;
        ready_.notify_one();
        return S_OK;
    }
    STDMETHODIMP SetStreamState(MF_STREAM_STATE state) override {
        std::lock_guard lock(mutex_);
        if (closed_) return MF_E_SHUTDOWN;
        if (state < MF_STREAM_STATE_STOPPED || state > MF_STREAM_STATE_RUNNING) return E_INVALIDARG;
        if (state == MF_STREAM_STATE_RUNNING && !thread_.joinable()) return MF_E_INVALID_STATE_TRANSITION;
        setState(state);
        return S_OK;
    }
    STDMETHODIMP GetStreamState(MF_STREAM_STATE* state) override {
        if (!state) return E_POINTER;
        std::lock_guard lock(mutex_);
        if (closed_) return MF_E_SHUTDOWN;
        *state = state_;
        return S_OK;
    }
    HRESULT getAttributes(IMFAttributes** result) { return attributes_.CopyTo(result); }

    HRESULT start(IMFMediaType* type, const PROPVARIANT& startTime) {
        Format format{};
        GUID subtype{};
        UINT32 denominator = 0;
        CHECK_HR(type->GetGUID(MF_MT_SUBTYPE, &subtype));
        CHECK_HR(MFGetAttributeSize(type, MF_MT_FRAME_SIZE, &format.width, &format.height));
        CHECK_HR(MFGetAttributeRatio(type, MF_MT_FRAME_RATE, &format.fps, &denominator));
        bool supported = false;
        for (auto f : formats) {
            if (format.width == f.width && format.height == f.height && format.fps == f.fps) supported = true;
        }
        if (!supported || denominator != 1 || subtype != MFVideoFormat_NV12) return MF_E_INVALIDMEDIATYPE;
        std::lock_guard lock(mutex_);
        if (closed_) return MF_E_SHUTDOWN;
        try {
            if (!thread_.joinable()) thread_ = std::thread(&Stream::produce, this);
        } catch (...) {
            return E_OUTOFMEMORY;
        }
        if (format_.width != format.width || format_.height != format.height || format_.fps != format.fps) {
            ++epoch_;
            next_ = {};
        }
        format_ = format;
        ComPtr<IMFMediaTypeHandler> handler;
        CHECK_HR(descriptor_->GetMediaTypeHandler(&handler));
        CHECK_HR(handler->SetCurrentMediaType(type));
        CHECK_HR(events_->QueueEventParamVar(MEStreamStarted, GUID_NULL, S_OK, &startTime));
        setState(MF_STREAM_STATE_RUNNING);
        return S_OK;
    }

    HRESULT stop() {
        std::lock_guard lock(mutex_);
        setState(MF_STREAM_STATE_STOPPED);
        return events_->QueueEventParamVar(MEStreamStopped, GUID_NULL, S_OK, nullptr);
    }

    void shutdown() {
        {
            std::lock_guard lock(mutex_);
            if (closed_) return;
            closed_ = true;
            setState(MF_STREAM_STATE_STOPPED);
            ready_.notify_one();
        }
        if (thread_.joinable()) thread_.join();
        if (events_) events_->Shutdown();
    }

private:
    void setState(MF_STREAM_STATE state) {
        if (state_ == state) return;
        state_ = state;
        ++epoch_;
        next_ = {};
        if (state == MF_STREAM_STATE_STOPPED) {
            for (auto& token : tokens_) token.Reset();
            head_ = count_ = 0;
        }
        ready_.notify_one();
    }

    HRESULT makeSample(Format format, IUnknown* token, IMFSample** result) {
        ComPtr<IMFMediaBuffer> buffer;
        CHECK_HR(MFCreate2DMediaBuffer(format.width, format.height, MFVideoFormat_NV12.Data1, FALSE, &buffer));
        ComPtr<IMF2DBuffer2> twoD;
        CHECK_HR(buffer.As(&twoD));
        BYTE *scan = nullptr, *base = nullptr;
        LONG pitch = 0;
        DWORD length = 0;
        CHECK_HR(twoD->Lock2DSize(MF2DBuffer_LockFlags_Write, &scan, &pitch, &base, &length));
        if (scan < base || pitch < LONG(format.width) ||
            size_t(scan - base) + size_t(pitch) * format.height * 3 / 2 > length) {
            twoD->Unlock2D();
            return E_UNEXPECTED;
        }
        reader_.draw(slot_, scan, format.width, format.height, pitch);
        CHECK_HR(twoD->Unlock2D());
        CHECK_HR(buffer->SetCurrentLength(format.width * format.height * 3 / 2));
        ComPtr<IMFSample> sample;
        CHECK_HR(MFCreateSample(&sample));
        CHECK_HR(sample->AddBuffer(buffer.Get()));
        CHECK_HR(sample->SetSampleTime(MFGetSystemTime()));
        CHECK_HR(sample->SetSampleDuration(10000000LL / format.fps));
        if (token) CHECK_HR(sample->SetUnknown(MFSampleExtension_Token, token));
        *result = sample.Detach();
        return S_OK;
    }

    void produce() {
        const HRESULT apartment = CoInitializeEx(nullptr, COINIT_MULTITHREADED);
        std::unique_lock lock(mutex_);
        while (!closed_) {
            ready_.wait(lock, [&] { return closed_ || (state_ == MF_STREAM_STATE_RUNNING && count_ != 0); });
            if (closed_) break;
            const auto now = Clock::now();
            if (next_ > now) {
                ready_.wait_until(lock, next_);
                continue;
            }
            const auto format = format_;
            const auto epoch = epoch_;
            const auto step = std::chrono::nanoseconds(1000000000LL / format.fps);
            next_ = (next_ == Clock::time_point{} || now - next_ > step) ? now + step : next_ + step;
            auto token = std::move(tokens_[head_]);
            head_ = (head_ + 1) % tokens_.size();
            --count_;
            lock.unlock();
            ComPtr<IMFSample> sample;
            const HRESULT hr = makeSample(format, token.Get(), &sample);
            lock.lock();
            if (epoch != epoch_ || closed_) continue;
            if (SUCCEEDED(hr)) events_->QueueEventParamUnk(MEMediaSample, GUID_NULL, S_OK, sample.Get());
            else events_->QueueEventParamVar(MEError, GUID_NULL, hr, nullptr);
        }
        lock.unlock();
        if (SUCCEEDED(apartment)) CoUninitialize();
    }

    std::atomic<ULONG> refs_{1};
    const DWORD slot_;
    std::shared_ptr<SourceLink> parent_;
    ComPtr<IMFMediaEventQueue> events_;
    ComPtr<IMFStreamDescriptor> descriptor_;
    ComPtr<IMFAttributes> attributes_;
    std::mutex mutex_;
    std::condition_variable ready_;
    std::thread thread_;
    bool closed_ = false;
    MF_STREAM_STATE state_ = MF_STREAM_STATE_STOPPED;
    std::array<ComPtr<IUnknown>, 16> tokens_;
    size_t head_ = 0, count_ = 0;
    uint64_t epoch_ = 0;
    Format format_ = formats[0];
    Clock::time_point next_{};
    FrameReader reader_;
};

class Source final : public IMFMediaSourceEx, public IMFGetService, public IKsControl, private ModuleObject {
public:
    Source() : link_(std::make_shared<SourceLink>()) { link_->parent = this; }
    ~Source() { Shutdown(); }

    HRESULT initialize(DWORD slot) {
        CHECK_HR(MFCreateEventQueue(&events_));
        CHECK_HR(MFCreateAttributes(&attributes_, 3));
        CHECK_HR(attributes_->SetGUID(MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE, MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE_VIDCAP_GUID));
        CHECK_HR(attributes_->SetGUID(MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE_VIDCAP_CATEGORY, KSCATEGORY_VIDEO_CAMERA));
        CHECK_HR(attributes_->SetUINT32(MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE_VIDCAP_HW_SOURCE, FALSE));
        stream_.Attach(new (std::nothrow) Stream(slot, link_));
        if (!stream_) return E_OUTOFMEMORY;
        CHECK_HR(stream_->initialize());
        ComPtr<IMFStreamDescriptor> descriptor;
        CHECK_HR(stream_->GetStreamDescriptor(&descriptor));
        auto* raw = descriptor.Get();
        CHECK_HR(MFCreatePresentationDescriptor(1, &raw, &presentation_));
        return presentation_->SelectStream(0);
    }
    STDMETHODIMP QueryInterface(REFIID iid, void** out) override {
        if (!out) return E_POINTER;
        *out = nullptr;
        if (iid == __uuidof(IUnknown) || iid == __uuidof(IMFMediaEventGenerator) ||
            iid == __uuidof(IMFMediaSource) || iid == __uuidof(IMFMediaSourceEx)) {
            *out = static_cast<IMFMediaSourceEx*>(this);
        } else if (iid == __uuidof(IMFGetService)) {
            *out = static_cast<IMFGetService*>(this);
        } else if (iid == __uuidof(IKsControl)) {
            *out = static_cast<IKsControl*>(this);
        } else {
            return E_NOINTERFACE;
        }
        AddRef();
        return S_OK;
    }
    STDMETHODIMP_(ULONG) AddRef() override { return ++refs_; }
    STDMETHODIMP_(ULONG) Release() override {
        ULONG refs;
        {
            std::lock_guard lock(link_->mutex);
            refs = --refs_;
            if (!refs) link_->parent = nullptr;
        }
        if (!refs) delete this;
        return refs;
    }
    STDMETHODIMP GetEvent(DWORD flags, IMFMediaEvent** event) override { return events_->GetEvent(flags, event); }
    STDMETHODIMP BeginGetEvent(IMFAsyncCallback* cb, IUnknown* state) override { return events_->BeginGetEvent(cb, state); }
    STDMETHODIMP EndGetEvent(IMFAsyncResult* result, IMFMediaEvent** event) override { return events_->EndGetEvent(result, event); }
    STDMETHODIMP QueueEvent(MediaEventType type, REFGUID extended, HRESULT status, const PROPVARIANT* value) override {
        return events_->QueueEventParamVar(type, extended, status, value);
    }
    STDMETHODIMP GetCharacteristics(DWORD* flags) override {
        if (!flags) return E_POINTER;
        if (closed_) return MF_E_SHUTDOWN;
        *flags = MFMEDIASOURCE_IS_LIVE;
        return S_OK;
    }
    STDMETHODIMP CreatePresentationDescriptor(IMFPresentationDescriptor** out) override {
        if (closed_) return MF_E_SHUTDOWN;
        return presentation_->Clone(out);
    }
    STDMETHODIMP Start(IMFPresentationDescriptor* pd, const GUID* timeFormat, const PROPVARIANT* position) override {
        if (!pd || !position) return E_POINTER;
        if (timeFormat && *timeFormat != GUID_NULL) return MF_E_UNSUPPORTED_TIME_FORMAT;
        if (position->vt != VT_EMPTY && (position->vt != VT_I8 || position->hVal.QuadPart != 0))
            return MF_E_INVALIDREQUEST;
        std::lock_guard lock(mutex_);
        if (closed_) return MF_E_SHUTDOWN;
        BOOL selected = FALSE;
        ComPtr<IMFStreamDescriptor> descriptor;
        CHECK_HR(pd->GetStreamDescriptorByIndex(0, &selected, &descriptor));
        if (!selected) return MF_E_INVALIDREQUEST;
        DWORD id = 0;
        CHECK_HR(descriptor->GetStreamIdentifier(&id));
        if (id != 0) return MF_E_INVALIDSTREAMNUMBER;
        ComPtr<IMFMediaTypeHandler> handler;
        ComPtr<IMFMediaType> mediaType;
        CHECK_HR(descriptor->GetMediaTypeHandler(&handler));
        CHECK_HR(handler->GetCurrentMediaType(&mediaType));
        PROPVARIANT time{};
        time.vt = VT_I8;
        time.hVal.QuadPart = MFGetSystemTime();
        CHECK_HR(events_->QueueEventParamUnk(announced_ ? MEUpdatedStream : MENewStream, GUID_NULL, S_OK, stream_.Get()));
        announced_ = true;
        CHECK_HR(stream_->start(mediaType.Get(), time));
        started_ = true;
        return events_->QueueEventParamVar(MESourceStarted, GUID_NULL, S_OK, &time);
    }
    STDMETHODIMP Stop() override {
        std::lock_guard lock(mutex_);
        if (closed_) return MF_E_SHUTDOWN;
        if (started_) CHECK_HR(stream_->stop());
        started_ = false;
        return events_->QueueEventParamVar(MESourceStopped, GUID_NULL, S_OK, nullptr);
    }
    STDMETHODIMP Pause() override { return closed_ ? MF_E_SHUTDOWN : MF_E_INVALID_STATE_TRANSITION; }
    STDMETHODIMP Shutdown() override {
        std::lock_guard lock(mutex_);
        if (closed_.exchange(true)) return S_OK;
        {
            std::lock_guard parentLock(link_->mutex);
            link_->parent = nullptr;
        }
        if (stream_) stream_->shutdown();
        if (events_) events_->Shutdown();
        return S_OK;
    }
    STDMETHODIMP GetSourceAttributes(IMFAttributes** out) override {
        if (closed_) return MF_E_SHUTDOWN;
        return attributes_.CopyTo(out);
    }
    STDMETHODIMP GetStreamAttributes(DWORD id, IMFAttributes** out) override {
        if (closed_) return MF_E_SHUTDOWN;
        if (id != 0) return MF_E_INVALIDSTREAMNUMBER;
        return stream_->getAttributes(out);
    }
    STDMETHODIMP SetD3DManager(IUnknown*) override { return closed_ ? MF_E_SHUTDOWN : S_OK; }
    STDMETHODIMP GetService(REFGUID, REFIID, void** out) override {
        if (!out) return E_POINTER;
        *out = nullptr;
        return closed_ ? MF_E_SHUTDOWN : MF_E_UNSUPPORTED_SERVICE;
    }
    STDMETHODIMP KsProperty(PKSPROPERTY, ULONG, LPVOID, ULONG, ULONG* bytes) override {
        if (bytes) *bytes = 0;
        return closed_ ? MF_E_SHUTDOWN : HRESULT_FROM_WIN32(ERROR_SET_NOT_FOUND);
    }
    STDMETHODIMP KsMethod(PKSMETHOD, ULONG, LPVOID, ULONG, ULONG*) override { return E_NOTIMPL; }
    STDMETHODIMP KsEvent(PKSEVENT, ULONG, LPVOID, ULONG, ULONG*) override { return E_NOTIMPL; }

private:
    std::atomic<ULONG> refs_{1};
    std::atomic<bool> closed_{false};
    std::mutex mutex_;
    bool started_ = false;
    bool announced_ = false;
    std::shared_ptr<SourceLink> link_;
    ComPtr<Stream> stream_;
    ComPtr<IMFMediaEventQueue> events_;
    ComPtr<IMFPresentationDescriptor> presentation_;
    ComPtr<IMFAttributes> attributes_;
};

class Activation final : public IMFActivate, private ModuleObject {
public:
    explicit Activation(DWORD slot) : slot_(slot) {}
    HRESULT initialize() { return MFCreateAttributes(&attributes_, 4); }
    STDMETHODIMP QueryInterface(REFIID iid, void** out) override {
        if (!out) return E_POINTER;
        *out = nullptr;
        if (iid != __uuidof(IUnknown) && iid != __uuidof(IMFAttributes) && iid != __uuidof(IMFActivate))
            return E_NOINTERFACE;
        *out = static_cast<IMFActivate*>(this);
        AddRef();
        return S_OK;
    }
    STDMETHODIMP_(ULONG) AddRef() override { return ++refs_; }
    STDMETHODIMP_(ULONG) Release() override {
        auto refs = --refs_;
        if (!refs) delete this;
        return refs;
    }
    STDMETHODIMP ActivateObject(REFIID iid, void** out) override {
        if (!out) return E_POINTER;
        *out = nullptr;
        std::lock_guard lock(mutex_);
        try {
            if (!source_) {
                ComPtr<Source> source;
                source.Attach(new Source);
                CHECK_HR(source->initialize(slot_));
                ComPtr<IMFAttributes> attributes;
                CHECK_HR(source->GetSourceAttributes(&attributes));
                CHECK_HR(attributes_->CopyAllItems(attributes.Get()));
                source_ = source;
            }
            return source_->QueryInterface(iid, out);
        } catch (...) {
            return E_OUTOFMEMORY;
        }
    }
    STDMETHODIMP ShutdownObject() override {
        std::lock_guard lock(mutex_);
        if (source_) source_->Shutdown();
        source_.Reset();
        return S_OK;
    }
    STDMETHODIMP DetachObject() override {
        std::lock_guard lock(mutex_);
        source_.Reset();
        return S_OK;
    }

    // The frame server sets its activation attributes before asking for the source.
#define DELEGATE(method, signature, args) STDMETHODIMP method signature override { return attributes_->method args; }
    DELEGATE(GetItem, (REFGUID key, PROPVARIANT* value), (key, value))
    DELEGATE(GetItemType, (REFGUID key, MF_ATTRIBUTE_TYPE* type), (key, type))
    DELEGATE(CompareItem, (REFGUID key, REFPROPVARIANT value, BOOL* equal), (key, value, equal))
    DELEGATE(Compare, (IMFAttributes* other, MF_ATTRIBUTES_MATCH_TYPE type, BOOL* equal), (other, type, equal))
    DELEGATE(GetUINT32, (REFGUID key, UINT32* value), (key, value))
    DELEGATE(GetUINT64, (REFGUID key, UINT64* value), (key, value))
    DELEGATE(GetDouble, (REFGUID key, double* value), (key, value))
    DELEGATE(GetGUID, (REFGUID key, GUID* value), (key, value))
    DELEGATE(GetStringLength, (REFGUID key, UINT32* count), (key, count))
    DELEGATE(GetString, (REFGUID key, LPWSTR value, UINT32 size, UINT32* count), (key, value, size, count))
    DELEGATE(GetAllocatedString, (REFGUID key, LPWSTR* value, UINT32* count), (key, value, count))
    DELEGATE(GetBlobSize, (REFGUID key, UINT32* count), (key, count))
    DELEGATE(GetBlob, (REFGUID key, BYTE* value, UINT32 size, UINT32* count), (key, value, size, count))
    DELEGATE(GetAllocatedBlob, (REFGUID key, BYTE** value, UINT32* count), (key, value, count))
    DELEGATE(GetUnknown, (REFGUID key, REFIID iid, void** value), (key, iid, value))
    DELEGATE(SetItem, (REFGUID key, REFPROPVARIANT value), (key, value))
    DELEGATE(DeleteItem, (REFGUID key), (key))
    DELEGATE(DeleteAllItems, (), ())
    DELEGATE(SetUINT32, (REFGUID key, UINT32 value), (key, value))
    DELEGATE(SetUINT64, (REFGUID key, UINT64 value), (key, value))
    DELEGATE(SetDouble, (REFGUID key, double value), (key, value))
    DELEGATE(SetGUID, (REFGUID key, REFGUID value), (key, value))
    DELEGATE(SetString, (REFGUID key, LPCWSTR value), (key, value))
    DELEGATE(SetBlob, (REFGUID key, const BYTE* value, UINT32 count), (key, value, count))
    DELEGATE(SetUnknown, (REFGUID key, IUnknown* value), (key, value))
    DELEGATE(LockStore, (), ())
    DELEGATE(UnlockStore, (), ())
    DELEGATE(GetCount, (UINT32* count), (count))
    DELEGATE(GetItemByIndex, (UINT32 index, GUID* key, PROPVARIANT* value), (index, key, value))
    DELEGATE(CopyAllItems, (IMFAttributes* destination), (destination))
#undef DELEGATE

private:
    const DWORD slot_;
    std::atomic<ULONG> refs_{1};
    std::mutex mutex_;
    ComPtr<IMFAttributes> attributes_;
    ComPtr<Source> source_;
};

class Factory final : public IClassFactory, private ModuleObject {
public:
    explicit Factory(DWORD slot) : slot_(slot) {}
    STDMETHODIMP QueryInterface(REFIID iid, void** out) override {
        if (!out) return E_POINTER;
        *out = nullptr;
        if (iid != __uuidof(IUnknown) && iid != __uuidof(IClassFactory)) return E_NOINTERFACE;
        *out = static_cast<IClassFactory*>(this);
        AddRef();
        return S_OK;
    }
    STDMETHODIMP_(ULONG) AddRef() override { return ++refs_; }
    STDMETHODIMP_(ULONG) Release() override {
        auto refs = --refs_;
        if (!refs) delete this;
        return refs;
    }
    STDMETHODIMP CreateInstance(IUnknown* outer, REFIID iid, void** out) override {
        if (!out) return E_POINTER;
        *out = nullptr;
        if (outer) return CLASS_E_NOAGGREGATION;
        try {
            ComPtr<Activation> activation;
            activation.Attach(new Activation(slot_));
            CHECK_HR(activation->initialize());
            if (iid == __uuidof(IMFMediaSource) || iid == __uuidof(IMFMediaSourceEx))
                return activation->ActivateObject(iid, out);
            return activation->QueryInterface(iid, out);
        } catch (...) {
            return E_OUTOFMEMORY;
        }
    }
    STDMETHODIMP LockServer(BOOL lock) override {
        if (lock) ++moduleRefs;
        else --moduleRefs;
        return S_OK;
    }
private:
    const DWORD slot_;
    std::atomic<ULONG> refs_{1};
};

} // namespace

STDAPI DllGetClassObject(REFCLSID cls, REFIID iid, void** out) {
    if (!out) return E_POINTER;
    *out = nullptr;
    for (DWORD i = 1; i <= maxCameras; ++i) {
        if (cls != CameraClass(i)) continue;
        ComPtr<Factory> factory;
        factory.Attach(new (std::nothrow) Factory(i));
        if (!factory) return E_OUTOFMEMORY;
        return factory->QueryInterface(iid, out);
    }
    return CLASS_E_CLASSNOTAVAILABLE;
}

STDAPI DllCanUnloadNow() { return moduleRefs ? S_FALSE : S_OK; }

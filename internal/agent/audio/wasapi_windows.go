//go:build windows && !no_audio

package audio

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	audclntShareModeShared           = 0
	audclntStreamFlagsLoopback       = 0x00020000
	audclntStreamFlagsAutoConvertPCM = 0x80000000
	audclntStreamFlagsSRCDefault     = 0x08000000
	waveFormatPCM                    = 1
)

var (
	iidIAudioClient        = comGUID{0x1CB9AD4C, 0xDBFA, 0x4C32, [8]byte{0xB1, 0x78, 0xC2, 0xF5, 0x68, 0xA7, 0x03, 0xB2}}
	iidIAudioRenderClient  = comGUID{0xF294ACFC, 0x3146, 0x4483, [8]byte{0xA7, 0xBF, 0xAD, 0xDC, 0xA7, 0xC2, 0x60, 0xE2}}
	iidIAudioCaptureClient = comGUID{0xC8ADBD64, 0xE71E, 0x48A0, [8]byte{0xA4, 0xDE, 0x18, 0x5C, 0x39, 0x5C, 0xD3, 0x17}}
)

// WAVEFORMATEX (18 bytes packed).
type waveFormatEx struct {
	WFormatTag      uint16
	NChannels       uint16
	NSamplesPerSec  uint32
	NAvgBytesPerSec uint32
	NBlockAlign     uint16
	WBitsPerSample  uint16
	CbSize          uint16
}

func makePCMFormat(fmtSpec Format) waveFormatEx {
	if fmtSpec.SampleRate == 0 {
		fmtSpec = DefaultFormat
	}
	blockAlign := uint16(fmtSpec.Channels) * uint16(fmtSpec.BitDepth/8)
	return waveFormatEx{
		WFormatTag:      waveFormatPCM,
		NChannels:       uint16(fmtSpec.Channels),
		NSamplesPerSec:  fmtSpec.SampleRate,
		NAvgBytesPerSec: fmtSpec.SampleRate * uint32(blockAlign),
		NBlockAlign:     blockAlign,
		WBitsPerSample:  uint16(fmtSpec.BitDepth),
		CbSize:          0,
	}
}

func openMMDevice(enum uintptr, deviceID string, flow uint32) (uintptr, error) {
	if deviceID == "" {
		var dev uintptr
		hr, _, _ := syscall.SyscallN(vtblMethod(enum, 4), enum, uintptr(flow), eConsole, uintptr(unsafe.Pointer(&dev)))
		if hr != 0 || dev == 0 {
			return 0, fmt.Errorf("wasapi: GetDefaultAudioEndpoint failed hr=0x%x", hr)
		}
		return dev, nil
	}
	idPtr, err := syscall.UTF16PtrFromString(deviceID)
	if err != nil {
		return 0, err
	}
	// IMMDeviceEnumerator::GetDevice = vtbl[5]
	var dev uintptr
	hr, _, _ := syscall.SyscallN(vtblMethod(enum, 5), enum, uintptr(unsafe.Pointer(idPtr)), uintptr(unsafe.Pointer(&dev)))
	if hr != 0 || dev == 0 {
		return 0, fmt.Errorf("wasapi: GetDevice(%s) failed hr=0x%x", deviceID, hr)
	}
	return dev, nil
}

type wasapiSink struct {
	deviceID string
	fmt      Format
	jb       *JitterBuffer
	stopCh   chan struct{}
	closed   atomic.Bool
	wg       sync.WaitGroup
}

// OpenPlatformAudioSink opens a specific Windows WASAPI render device (speaker/headphone/USB/S/PDIF/BT)
// using shared mode with OS auto-conversion from 48kHz/16-bit stereo PCM.
func OpenPlatformAudioSink(deviceID string, fmtSpec Format) (Sink, error) {
	if fmtSpec.SampleRate == 0 {
		fmtSpec = DefaultFormat
	}
	return &wasapiSink{
		deviceID: deviceID,
		fmt:      fmtSpec,
		jb:       NewJitterBuffer(defaultRingCap, DefaultFrameBytes*8),
		stopCh:   make(chan struct{}),
	}, nil
}

func (s *wasapiSink) ID() string                  { return s.deviceID }
func (s *wasapiSink) SupportedFormats() []Format  { return []Format{DefaultFormat} }
func (s *wasapiSink) SetVolume(db float32) error  { _ = db; return nil }
func (s *wasapiSink) WriteFrame(frame Frame) error {
	if s.closed.Load() {
		return nil
	}
	s.jb.Write(frame.Data)
	return nil
}

func (s *wasapiSink) Open(ctx context.Context, fmtSpec Format, targetJitter time.Duration) error {
	if fmtSpec.SampleRate > 0 {
		s.fmt = fmtSpec
	}
	if targetJitter > 0 {
		bytesPerSec := int(s.fmt.SampleRate) * int(s.fmt.Channels) * int(s.fmt.BitDepth/8)
		s.jb = NewJitterBuffer(defaultRingCap, bytesPerSec*int(targetJitter.Milliseconds())/1000)
	}

	readyCh := make(chan error, 1)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
		if hr == 0 || hr == 1 {
			defer procCoUninitialize.Call()
		}

		var enum uintptr
		hr, _, _ = procCoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll,
			uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&enum)),
		)
		if hr != 0 || enum == 0 {
			readyCh <- fmt.Errorf("wasapi: CoCreateInstance failed hr=0x%x", hr)
			return
		}
		defer comRelease(enum)

		dev, err := openMMDevice(enum, s.deviceID, eRender)
		if err != nil {
			readyCh <- err
			return
		}
		defer comRelease(dev)

		// IMMDevice::Activate = vtbl[3]
		var client uintptr
		hr, _, _ = syscall.SyscallN(vtblMethod(dev, 3), dev, uintptr(unsafe.Pointer(&iidIAudioClient)), clsctxAll, 0, uintptr(unsafe.Pointer(&client)))
		if hr != 0 || client == 0 {
			readyCh <- fmt.Errorf("wasapi: Activate IAudioClient failed hr=0x%x", hr)
			return
		}
		defer comRelease(client)

		wfx := makePCMFormat(s.fmt)
		var bufDuration int64 = 1000000 // 100ms in 100ns units
		flags := uintptr(audclntStreamFlagsAutoConvertPCM | audclntStreamFlagsSRCDefault)
		// IAudioClient::Initialize = vtbl[3]
		hr, _, _ = syscall.SyscallN(vtblMethod(client, 3), client, audclntShareModeShared, flags, uintptr(bufDuration), 0, uintptr(unsafe.Pointer(&wfx)), 0)
		if hr != 0 {
			readyCh <- fmt.Errorf("wasapi: Initialize render failed hr=0x%x", hr)
			return
		}

		// IAudioClient::GetBufferSize = vtbl[4]
		var bufFrames uint32
		syscall.SyscallN(vtblMethod(client, 4), client, uintptr(unsafe.Pointer(&bufFrames)))

		// IAudioClient::GetService = vtbl[14]
		var renderClient uintptr
		hr, _, _ = syscall.SyscallN(vtblMethod(client, 14), client, uintptr(unsafe.Pointer(&iidIAudioRenderClient)), uintptr(unsafe.Pointer(&renderClient)))
		if hr != 0 || renderClient == 0 {
			readyCh <- fmt.Errorf("wasapi: GetService IAudioRenderClient failed hr=0x%x", hr)
			return
		}
		defer comRelease(renderClient)

		// IAudioClient::Start = vtbl[10]
		hr, _, _ = syscall.SyscallN(vtblMethod(client, 10), client)
		if hr != 0 {
			readyCh <- fmt.Errorf("wasapi: Start render failed hr=0x%x", hr)
			return
		}
		defer syscall.SyscallN(vtblMethod(client, 11), client) // Stop

		readyCh <- nil
		frameBytes := int(wfx.NBlockAlign)
		scratch := make([]byte, int(bufFrames)*frameBytes)

		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.stopCh:
				return
			case <-ticker.C:
				// IAudioClient::GetCurrentPadding = vtbl[6]
				var padding uint32
				if hr, _, _ := syscall.SyscallN(vtblMethod(client, 6), client, uintptr(unsafe.Pointer(&padding))); hr != 0 {
					continue
				}
				avail := bufFrames - padding
				if avail == 0 {
					continue
				}
				// IAudioRenderClient::GetBuffer = vtbl[3]
				var pData uintptr
				if hr, _, _ := syscall.SyscallN(vtblMethod(renderClient, 3), renderClient, uintptr(avail), uintptr(unsafe.Pointer(&pData))); hr != 0 || pData == 0 {
					continue
				}
				need := int(avail) * frameBytes
				if need > len(scratch) {
					need = len(scratch)
				}
				n := s.jb.Read(scratch[:need])
				for i := n; i < need; i++ {
					scratch[i] = 0 // Underrun silence
				}
				dst := unsafe.Slice((*byte)(unsafe.Pointer(pData)), need)
				copy(dst, scratch[:need])
				// IAudioRenderClient::ReleaseBuffer = vtbl[4]
				syscall.SyscallN(vtblMethod(renderClient, 4), renderClient, uintptr(avail), 0)
			}
		}
	}()

	return <-readyCh
}

func (s *wasapiSink) Close() error {
	if s.closed.CompareAndSwap(false, true) {
		close(s.stopCh)
	}
	s.wg.Wait()
	return nil
}

type wasapiSource struct {
	deviceID string
	loopback bool
	fmt      Format
	pcmCh    chan []byte
	stopCh   chan struct{}
	closed   atomic.Bool
	seq      atomic.Uint32
	wg       sync.WaitGroup
}

// OpenPlatformAudioSource opens a Windows microphone (loopback=false) or default render
// system loopback (loopback=true) for low-latency A2A audio streaming.
func OpenPlatformAudioSource(deviceID string, loopback bool, fmtSpec Format) (Source, error) {
	if fmtSpec.SampleRate == 0 {
		fmtSpec = DefaultFormat
	}
	return &wasapiSource{
		deviceID: deviceID,
		loopback: loopback,
		fmt:      fmtSpec,
		pcmCh:    make(chan []byte, 64),
		stopCh:   make(chan struct{}),
	}, nil
}

func (s *wasapiSource) ID() string                 { return s.deviceID }
func (s *wasapiSource) SupportedFormats() []Format { return []Format{DefaultFormat} }

func (s *wasapiSource) Open(ctx context.Context, fmtSpec Format) error {
	if fmtSpec.SampleRate > 0 {
		s.fmt = fmtSpec
	}
	readyCh := make(chan error, 1)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
		if hr == 0 || hr == 1 {
			defer procCoUninitialize.Call()
		}

		var enum uintptr
		hr, _, _ = procCoCreateInstance.Call(
			uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll,
			uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&enum)),
		)
		if hr != 0 || enum == 0 {
			readyCh <- fmt.Errorf("wasapi: CoCreateInstance failed hr=0x%x", hr)
			return
		}
		defer comRelease(enum)

		flow := uint32(eCapture)
		flags := uintptr(audclntStreamFlagsAutoConvertPCM | audclntStreamFlagsSRCDefault)
		if s.loopback {
			flow = eRender
			flags |= audclntStreamFlagsLoopback
		}
		dev, err := openMMDevice(enum, s.deviceID, flow)
		if err != nil {
			readyCh <- err
			return
		}
		defer comRelease(dev)

		var client uintptr
		hr, _, _ = syscall.SyscallN(vtblMethod(dev, 3), dev, uintptr(unsafe.Pointer(&iidIAudioClient)), clsctxAll, 0, uintptr(unsafe.Pointer(&client)))
		if hr != 0 || client == 0 {
			readyCh <- fmt.Errorf("wasapi: Activate IAudioClient capture failed hr=0x%x", hr)
			return
		}
		defer comRelease(client)

		wfx := makePCMFormat(s.fmt)
		var bufDuration int64 = 1000000 // 100ms
		hr, _, _ = syscall.SyscallN(vtblMethod(client, 3), client, audclntShareModeShared, flags, uintptr(bufDuration), 0, uintptr(unsafe.Pointer(&wfx)), 0)
		if hr != 0 {
			readyCh <- fmt.Errorf("wasapi: Initialize capture failed hr=0x%x", hr)
			return
		}

		var capClient uintptr
		hr, _, _ = syscall.SyscallN(vtblMethod(client, 14), client, uintptr(unsafe.Pointer(&iidIAudioCaptureClient)), uintptr(unsafe.Pointer(&capClient)))
		if hr != 0 || capClient == 0 {
			readyCh <- fmt.Errorf("wasapi: GetService IAudioCaptureClient failed hr=0x%x", hr)
			return
		}
		defer comRelease(capClient)

		hr, _, _ = syscall.SyscallN(vtblMethod(client, 10), client)
		if hr != 0 {
			readyCh <- fmt.Errorf("wasapi: Start capture failed hr=0x%x", hr)
			return
		}
		defer syscall.SyscallN(vtblMethod(client, 11), client)

		readyCh <- nil
		frameBytes := int(wfx.NBlockAlign)
		pending := make([]byte, 0, DefaultFrameBytes*4)

		ticker := time.NewTicker(4 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.stopCh:
				return
			case <-ticker.C:
				for {
					// IAudioCaptureClient::GetNextPacketSize = vtbl[5]
					var pktFrames uint32
					if hr, _, _ := syscall.SyscallN(vtblMethod(capClient, 5), capClient, uintptr(unsafe.Pointer(&pktFrames))); hr != 0 || pktFrames == 0 {
						break
					}
					var pData uintptr
					var numFrames, pktFlags uint32
					// IAudioCaptureClient::GetBuffer = vtbl[3]
					if hr, _, _ := syscall.SyscallN(vtblMethod(capClient, 3), capClient, uintptr(unsafe.Pointer(&pData)), uintptr(unsafe.Pointer(&numFrames)), uintptr(unsafe.Pointer(&pktFlags)), 0, 0); hr != 0 {
						break
					}
					byteCount := int(numFrames) * frameBytes
					if pktFlags&0x2 != 0 || pData == 0 { // AUDCLNT_BUFFERFLAGS_SILENT
						pending = append(pending, make([]byte, byteCount)...)
					} else {
						src := unsafe.Slice((*byte)(unsafe.Pointer(pData)), byteCount)
						pending = append(pending, src...)
					}
					// IAudioCaptureClient::ReleaseBuffer = vtbl[4]
					syscall.SyscallN(vtblMethod(capClient, 4), capClient, uintptr(numFrames))

					for len(pending) >= DefaultFrameBytes {
						chunk := make([]byte, DefaultFrameBytes)
						copy(chunk, pending[:DefaultFrameBytes])
						pending = append(pending[:0], pending[DefaultFrameBytes:]...)
						select {
						case s.pcmCh <- chunk:
						default:
						}
					}
				}
			}
		}
	}()

	return <-readyCh
}

func (s *wasapiSource) ReadFrame(ctx context.Context, dst []byte) (Frame, error) {
	select {
	case <-ctx.Done():
		return Frame{}, ctx.Err()
	case <-s.stopCh:
		return Frame{}, context.Canceled
	case chunk := <-s.pcmCh:
		n := copy(dst, chunk)
		return Frame{
			Seq:         s.seq.Add(1),
			TimestampUS: uint64(time.Now().UnixMicro()),
			Data:        dst[:n],
		}, nil
	}
}

func (s *wasapiSource) Close() error {
	if s.closed.CompareAndSwap(false, true) {
		close(s.stopCh)
	}
	s.wg.Wait()
	return nil
}

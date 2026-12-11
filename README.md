# Audio Output Switcher for Windows

A tiny, zero-dependency Windows utility that cycles your default **audio output device** every time you run it.

Pin it to the taskbar, press `Win+1`, and the sound jumps to the next device. No window, no tray icon, no background process — it switches, shows a corner notification for 5 seconds, and exits.

```
Headphones  →  Speakers  →  Anything else  →  back to Headphones
```

## Why

The original author's story, which is why this exists: a tool like this used to be pinned to the taskbar, `Win+1` switched audio, and then a system reinstall wiped it and it could not be found anywhere again. So it was rebuilt from scratch — plus one thing the original lacked: **a toast that tells you which device you just switched to**.

Typical use case: exactly two outputs (headphones and speakers). Disable everything else in Windows sound settings and the cycle becomes a simple two-way toggle.

## Features

- **One run = one switch.** No daemon, no polling, no configuration file.
- **Fully silent by default.** Compiled with `-H windowsgui`, so no console window flashes. Success produces no dialog at all.
- **Corner toast.** A dark card appears above the taskbar, bottom-right, for 5 seconds with the new device name.
- **All three roles set.** Console, Multimedia and Communications are all pointed at the same device, so communication apps do not stay on the old output.
- **Verified, not assumed.** After setting, the program reads all three roles back. If any of them did not take effect, it reports an error instead of silently claiming success.
- **Deterministic order.** Devices are sorted by category, then name, then endpoint ID — the cycle is identical on every run, and duplicate names are numbered (`Speakers #1`, `Speakers #2`).
- **Readable errors.** `HRESULT` codes are translated into plain-language causes (e.g. `0x80040154` → Windows Audio service may not be running).
- **Single 1.7 MB static executable.** No installer, no runtime, no third-party libraries. Copy it anywhere and run it.

## Usage

1. Put `切换音频输出.exe` (or a build of it) anywhere on disk.
2. Drag it to the taskbar to pin it — first position lets you trigger it with `Win+1`.
3. Press `Win+1` or double-click it. Audio switches, a card shows the new device.
4. To make the cycle predictable, open **Settings → System → Sound** and disable outputs you never use (monitor speakers, virtual cables, etc.). Only enabled devices participate.

### Device order

Devices are grouped in this order:

| Rank | Matched by device name |
|---|---|
| 0 | `耳机`, `耳麦`, `headphone`, `headset`, `earphone` |
| 1 | `扬声器`, `speaker` |
| 2 | everything else (monitors, DACs, HDMI outputs, virtual devices) |

Within a rank, sorting is by name and then by endpoint ID, so the sequence never drifts between runs.

### List devices

```bat
切换音频输出.exe --list
```

Shows every enabled output in cycle order, marks the current default with `*`, and warns if the three roles point at different devices.

## Build from source

Requires Go 1.21+ and nothing else — the program uses only the standard library plus `ole32` / `user32` / `gdi32` / `kernel32`.

```bash
git clone https://github.com/gzhao427-beep/-.git
cd "音频切换工具"
go build -trimpath -ldflags "-H windowsgui -s -w" -o "切换音频输出.exe" .
```

`-H windowsgui` is the part that removes the console window. Without it, double-clicking flashes a black box.

## How it works

**Device switching** uses the Core Audio COM API: `IMMDeviceEnumerator` enumerates active render endpoints, and `IPolicyConfig::SetDefaultEndpoint` (an undocumented interface, vtable index 13) assigns the default for a given role. The `PROPVARIANT` / `PROPERTYKEY` struct layouts are asserted at startup, so a compiler or architecture mismatch fails loudly instead of silently reading the wrong memory.

**The toast is not a Windows notification.** Native toasts require the application to be registered with an AUMID; an unregistered standalone exe calls the API and it fails silently. So the card is a self-drawn borderless layered window instead: topmost, `WS_EX_NOACTIVATE` (never steals focus from what you are watching), `HTTRANSPARENT` (clicks pass through to the window underneath), no taskbar entry, DPI-aware, destroyed 5 seconds after creation.

## Requirements

- Windows 10 or 11, x64
- Windows Audio service running (the default)

## Related

- `main.go` — the whole program, ~750 lines, Chinese comments
- `使用说明.txt` — Chinese usage notes

## License

No license file is included yet. Without one, the code is technically all rights reserved.

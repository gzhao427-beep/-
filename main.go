//go:build windows

// 一键循环切换 Windows 默认音频输出设备
// 双击运行一次：耳机 → 扬声器 → 其他(如显示器) → 耳机
// 静默执行，不弹窗口、不留后台；仅在出错或 --list 时用对话框显示结果
package main

import (
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// ---------- 基础 COM 定义 ----------

type GUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	CLSIDMMDeviceEnumerator = GUID{0xBCDE0395, 0xE52F, 0x467C, [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	IIDIMMDeviceEnumerator  = GUID{0xA95664D2, 0x9614, 0x4F35, [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	CLSIDPolicyConfig       = GUID{0x870AF99C, 0x171D, 0x4F9E, [8]byte{0xAF, 0x0D, 0xE6, 0x3D, 0xF4, 0x0C, 0x2B, 0xC9}}
	IIDIPolicyConfig        = GUID{0xF8679F50, 0x850A, 0x41CF, [8]byte{0x9C, 0x72, 0x43, 0x0F, 0x29, 0x02, 0x90, 0xC8}}
	PKEYDeviceFriendlyName  = GUID{0xA45C254E, 0xDF1C, 0x4EFD, [8]byte{0x80, 0x20, 0x67, 0xD1, 0x46, 0xA8, 0x50, 0xE0}}
)

const (
	PKEYFriendlyNamePID   = 14
	EDataFlowRender       = 0
	ERoleConsole          = 0
	ERoleMultimedia       = 1
	ERoleCommunications   = 2
	DeviceStateActive     = 1
	CLSCTXAll             = 23
	COINITApartmentThread = 2
	VT_LPWSTR             = 31

	mbOK            = 0x00000000
	mbIconError     = 0x00000010
	mbIconInfo      = 0x00000040
	mbSetForeground = 0x00010000
	mbTopMost       = 0x00040000

	// ---- 右下角提示窗 ----
	wsPopup          = 0x80000000
	wsExTopmost      = 0x00000008
	wsExToolWindow   = 0x00000080
	wsExNoActivate   = 0x08000000
	wsExLayered      = 0x00080000
	lwaAlpha         = 0x00000002
	swShowNoActivate = 4
	spiGetWorkArea   = 0x0030

	wmDestroy    = 0x0002
	wmClose      = 0x0010
	wmPaint      = 0x000F
	wmEraseBkgnd = 0x0014
	wmNcHitTest  = 0x0084

	dtLeft        = 0x0000
	dtVCenter     = 0x0004
	dtSingleLine  = 0x0020
	dtEndEllipsis = 0x00008000
	dtNoPrefix    = 0x00000800

	toastAlpha  = 242 // 0-255，轻微透明
	toastHoldMs = 5000
)

var (
	ole32    = syscall.NewLazyDLL("ole32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	user32   = syscall.NewLazyDLL("user32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")

	procCoInitializeEx   = ole32.NewProc("CoInitializeEx")
	procCoUninitialize   = ole32.NewProc("CoUninitialize")
	procCoCreateInstance = ole32.NewProc("CoCreateInstance")
	procCoTaskMemFree    = ole32.NewProc("CoTaskMemFree")
	procPropVariantClear = ole32.NewProc("PropVariantClear")

	procMessageBoxW = user32.NewProc("MessageBoxW")

	// 提示窗相关
	procRegisterClassExW        = user32.NewProc("RegisterClassExW")
	procCreateWindowExW         = user32.NewProc("CreateWindowExW")
	procDefWindowProcW          = user32.NewProc("DefWindowProcW")
	procShowWindow              = user32.NewProc("ShowWindow")
	procUpdateWindow            = user32.NewProc("UpdateWindow")
	procGetMessageW             = user32.NewProc("GetMessageW")
	procTranslateMessage        = user32.NewProc("TranslateMessage")
	procDispatchMessageW        = user32.NewProc("DispatchMessageW")
	procPostQuitMessage         = user32.NewProc("PostQuitMessage")
	procPostMessageW            = user32.NewProc("PostMessageW")
	procBeginPaint              = user32.NewProc("BeginPaint")
	procEndPaint                = user32.NewProc("EndPaint")
	procSetLayeredWindowAttribs = user32.NewProc("SetLayeredWindowAttributes")
	procSystemParametersInfoW   = user32.NewProc("SystemParametersInfoW")
	procFillRect                = user32.NewProc("FillRect")
	procDrawTextW               = user32.NewProc("DrawTextW")
	procGetModuleHandleW        = kernel32.NewProc("GetModuleHandleW")

	procCreateSolidBrush = gdi32.NewProc("CreateSolidBrush")
	procCreateFontW      = gdi32.NewProc("CreateFontW")
	procSelectObject     = gdi32.NewProc("SelectObject")
	procDeleteObject     = gdi32.NewProc("DeleteObject")
	procSetTextColor     = gdi32.NewProc("SetTextColor")
	procSetBkMode        = gdi32.NewProc("SetBkMode")
)

// PROPVARIANT 在 x64 下为 24 字节，字符串指针位于偏移 8
type propVariant struct {
	VT   uint16
	R1   uint16
	R2   uint16
	R3   uint16
	Val  *uint16 // 联合体，仅在 VT_LPWSTR 时作为字符串指针使用
	Tail uintptr
}

// PROPERTYKEY = GUID(16) + DWORD(4)
type propertyKey struct {
	FmtID GUID
	PID   uint32
}

func init() {
	// 布局一旦不符，后面所有指针读取都会错位；宁可当场报错，不要静默读错内存
	if unsafe.Sizeof(propVariant{}) != 24 {
		panic("PROPVARIANT 结构布局异常，编译环境不兼容")
	}
	if unsafe.Sizeof(propertyKey{}) != 20 {
		panic("PROPERTYKEY 结构布局异常，编译环境不兼容")
	}
}

// 读取以 NUL 结尾的 UTF-16 字符串。
// 必须按 NUL 逐字符扫描，不能像原来那样粗暴转换成 [512]uint16：
// 设备名/端点 ID 一旦超过 512 个码元，就会越界读到未映射内存而崩溃。
func utf16PtrToString(p *uint16) string {
	const maxUnits = 4096 // 仅为防御异常数据，正常字符串远短于此
	if p == nil {
		return ""
	}
	buf := unsafe.Slice(p, maxUnits)
	for i, u := range buf {
		if u == 0 {
			return syscall.UTF16ToString(buf[:i])
		}
	}
	return syscall.UTF16ToString(buf)
}

func comCall(obj uintptr, index int, args ...uintptr) uintptr {
	if obj == 0 {
		return 0x80004003 // E_POINTER
	}
	vtbl := *(*uintptr)(unsafe.Pointer(obj))
	fn := *(*uintptr)(unsafe.Pointer(vtbl + uintptr(index)*unsafe.Sizeof(uintptr(0))))
	full := append([]uintptr{obj}, args...)
	ret, _, _ := syscall.SyscallN(fn, full...)
	return ret
}

func release(obj uintptr) {
	if obj != 0 {
		comCall(obj, 2)
	}
}

func coCreate(clsid, iid *GUID) (uintptr, error) {
	var p uintptr
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(clsid)),
		0,
		CLSCTXAll,
		uintptr(unsafe.Pointer(iid)),
		uintptr(unsafe.Pointer(&p)),
	)
	if hr != 0 {
		return 0, hrError("创建音频接口", hr)
	}
	return p, nil
}

// ---------- 错误码说明 ----------

var hresultHints = map[uint32]string{
	0x80040154: "COM 类未注册，Windows Audio 服务可能未运行",
	0x80040111: "系统未提供音频策略接口，当前 Windows 版本可能已改动",
	0x80070005: "权限不足，拒绝访问",
	0x80070057: "参数无效，设备 ID 被系统拒绝",
	0x80070490: "找不到指定设备，可能已被拔出或禁用",
	0x800706BA: "音频服务不可达，请检查 Windows Audio 服务是否运行",
	0x800706BE: "调用音频服务失败，服务可能正在重启",
	0x88890004: "音频设备已失效，可能已被拔出或禁用",
	0x8889000A: "音频设备正被其他程序独占",
}

func hrError(op string, hr uintptr) error {
	code := uint32(hr)
	if hint, ok := hresultHints[code]; ok {
		return fmt.Errorf("%s失败：0x%08X（%s）", op, code, hint)
	}
	return fmt.Errorf("%s失败：0x%08X", op, code)
}

// ---------- 设备信息 ----------

type audioDevice struct {
	ID      string
	Name    string
	Display string
	Rank    int
	Index   int
}

func rankOf(name string) int {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "耳机"), strings.Contains(lower, "耳麦"),
		strings.Contains(lower, "headphone"), strings.Contains(lower, "headset"),
		strings.Contains(lower, "earphone"):
		return 0
	case strings.Contains(lower, "扬声器"), strings.Contains(lower, "speaker"):
		return 1
	default:
		return 2
	}
}

func friendlyName(device uintptr) string {
	var store uintptr
	if hr := comCall(device, 4, 0, uintptr(unsafe.Pointer(&store))); hr != 0 || store == 0 {
		return "(未知设备)"
	}
	defer release(store)

	pkey := propertyKey{FmtID: PKEYDeviceFriendlyName, PID: PKEYFriendlyNamePID}
	pv := propVariant{}
	hr := comCall(store, 5, uintptr(unsafe.Pointer(&pkey)), uintptr(unsafe.Pointer(&pv)))
	// 无论取值成功与否都要清理，否则 VT_LPWSTR 的字符串会泄漏
	defer procPropVariantClear.Call(uintptr(unsafe.Pointer(&pv)))

	if hr != 0 {
		return "(未知设备)"
	}
	if pv.VT != VT_LPWSTR || pv.Val == nil {
		return "(未命名)"
	}
	if name := utf16PtrToString(pv.Val); name != "" {
		return name
	}
	return "(未命名)"
}

func deviceID(device uintptr) string {
	var idPtr *uint16
	if hr := comCall(device, 5, uintptr(unsafe.Pointer(&idPtr))); hr != 0 || idPtr == nil {
		return ""
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(idPtr)))
	return utf16PtrToString(idPtr)
}

func enumDevices(enumerator uintptr) ([]audioDevice, error) {
	var collection uintptr
	if hr := comCall(enumerator, 3, EDataFlowRender, DeviceStateActive, uintptr(unsafe.Pointer(&collection))); hr != 0 {
		return nil, hrError("枚举音频设备", hr)
	}
	if collection == 0 {
		return nil, fmt.Errorf("枚举音频设备失败：返回空集合")
	}
	defer release(collection)

	var count uint32
	if hr := comCall(collection, 3, uintptr(unsafe.Pointer(&count))); hr != 0 {
		return nil, hrError("读取设备数量", hr)
	}

	list := make([]audioDevice, 0, count)
	for i := uint32(0); i < count; i++ {
		var dev uintptr
		if hr := comCall(collection, 4, uintptr(i), uintptr(unsafe.Pointer(&dev))); hr != 0 || dev == 0 {
			continue
		}
		id := deviceID(dev)
		name := friendlyName(dev)
		release(dev)
		if id == "" {
			continue
		}
		list = append(list, audioDevice{ID: id, Name: name, Rank: rankOf(name)})
	}

	// 排序要可复现：同类别按名称，名称相同再按 ID 兜底，
	// 否则同名设备的循环顺序会在两次运行之间漂移
	sort.SliceStable(list, func(a, b int) bool {
		if list[a].Rank != list[b].Rank {
			return list[a].Rank < list[b].Rank
		}
		if list[a].Name != list[b].Name {
			return list[a].Name < list[b].Name
		}
		return list[a].ID < list[b].ID
	})

	total := make(map[string]int, len(list))
	for _, d := range list {
		total[d.Name]++
	}
	seen := make(map[string]int, len(list))
	for i := range list {
		if total[list[i].Name] > 1 {
			seen[list[i].Name]++
			list[i].Display = fmt.Sprintf("%s #%d", list[i].Name, seen[list[i].Name])
		} else {
			list[i].Display = list[i].Name
		}
		list[i].Index = i
	}
	return list, nil
}

func defaultDeviceID(enumerator uintptr) string {
	var dev uintptr
	if hr := comCall(enumerator, 4, EDataFlowRender, ERoleMultimedia, uintptr(unsafe.Pointer(&dev))); hr != 0 || dev == 0 {
		return ""
	}
	defer release(dev)
	return deviceID(dev)
}

func defaultDeviceIDForRole(enumerator uintptr, role int) string {
	var dev uintptr
	if hr := comCall(enumerator, 4, EDataFlowRender, uintptr(role), uintptr(unsafe.Pointer(&dev))); hr != 0 || dev == 0 {
		return ""
	}
	defer release(dev)
	return deviceID(dev)
}

func setDefault(policy uintptr, id string, role int) uintptr {
	idPtr, err := syscall.UTF16PtrFromString(id)
	if err != nil {
		return 0x80070057 // E_INVALIDARG
	}
	// IPolicyConfig::SetDefaultEndpoint 位于 vtable 索引 13
	return comCall(policy, 13, uintptr(unsafe.Pointer(idPtr)), uintptr(role))
}

var allRoles = []struct {
	id   int
	name string
}{
	{ERoleConsole, "控制台"},
	{ERoleMultimedia, "多媒体"},
	{ERoleCommunications, "通讯"},
}

// ---------- 对话框（仅在出错或 --list 时使用） ----------

func messageBox(icon uintptr, text string) {
	body, err := syscall.UTF16PtrFromString(text)
	if err != nil {
		return
	}
	caption, _ := syscall.UTF16PtrFromString("音频输出切换")
	procMessageBoxW.Call(0,
		uintptr(unsafe.Pointer(body)),
		uintptr(unsafe.Pointer(caption)),
		mbOK|icon|mbSetForeground|mbTopMost)
}

// ---------- 右下角提示窗 ----------

// 说明：Windows 原生 Toast 要求应用预先注册 AUMID，独立 exe 未注册时调用会静默失败，
// 因此这里自建一个无边框置顶窗口：不抢焦点、点击穿透、无任务栏图标、5 秒后自动销毁。

type wndClassEx struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type rect struct {
	left, top, right, bottom int32
}

type winMsg struct {
	hwnd     uintptr
	message  uint32
	wParam   uintptr
	lParam   uintptr
	time     uint32
	pt       struct{ x, y int32 }
	lPrivate uint32
}

type paintStruct struct {
	hdc        uintptr
	fErase     int32
	_          int32
	rcPaint    rect
	fRestore   int32
	fIncUpdate int32
	reserved   [32]byte
}

const (
	colorToastBg  = 0x00202020 // COLORREF 为 0x00BBGGRR，此处三通道相同
	colorToastBar = 0x00FFC24C // #4CC2FF 强调色
	colorLabel    = 0x00B0B0B0 // 灰色小字
	colorName     = 0x00FFFFFF // 白色设备名
)

var (
	toastW, toastH int32
	toastBarW      int32
	toastPad       int32
	toastYLabel    int32
	toastHLabel    int32
	toastYName     int32
	toastHName     int32
	toastLabelText []uint16
	toastNameText  []uint16
	toastFontLabel uintptr
	toastFontName  uintptr
	toastBrushBg   uintptr
	toastBrushBar  uintptr
)

var toastWndProc = syscall.NewCallback(func(hwnd, msgID, wParam, lParam uintptr) uintptr {
	switch msgID {
	case wmPaint:
		paintToast(hwnd)
		return 0
	case wmEraseBkgnd:
		return 1 // 全部自绘，不需要系统擦背景，避免闪烁
	case wmNcHitTest:
		return ^uintptr(0) // HTTRANSPARENT：鼠标点击穿透，不挡住下面的窗口
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msgID, wParam, lParam)
	return r
})

func paintToast(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))

	bg := rect{0, 0, toastW, toastH}
	procFillRect.Call(hdc, uintptr(unsafe.Pointer(&bg)), toastBrushBg)
	bar := rect{0, 0, toastBarW, toastH}
	procFillRect.Call(hdc, uintptr(unsafe.Pointer(&bar)), toastBrushBar)

	procSetBkMode.Call(hdc, 1) // TRANSPARENT
	flags := uintptr(dtLeft | dtSingleLine | dtVCenter | dtEndEllipsis | dtNoPrefix)

	procSelectObject.Call(hdc, toastFontLabel)
	procSetTextColor.Call(hdc, colorLabel)
	r1 := rect{toastPad, toastYLabel, toastW - toastPad, toastYLabel + toastHLabel}
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(&toastLabelText[0])), ^uintptr(0),
		uintptr(unsafe.Pointer(&r1)), flags)

	procSelectObject.Call(hdc, toastFontName)
	procSetTextColor.Call(hdc, colorName)
	r2 := rect{toastPad, toastYName, toastW - toastPad, toastYName + toastHName}
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(&toastNameText[0])), ^uintptr(0),
		uintptr(unsafe.Pointer(&r2)), flags)

	procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
}

// 字体按屏幕像素直接指定，前提是进程声明了 DPI 感知，否则会被系统二次缩放而发虚
func enableDPIAwareness() {
	p := user32.NewProc("SetProcessDpiAwarenessContext")
	if err := p.Find(); err != nil {
		return // Win10 1703 之前没有这个接口，退回系统默认缩放
	}
	p.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2，即 (HANDLE)-4
}

func uiScale() float64 {
	p := user32.NewProc("GetDpiForSystem")
	if err := p.Find(); err != nil {
		return 1.0
	}
	dpi, _, _ := p.Call()
	if dpi == 0 {
		return 1.0
	}
	return float64(dpi) / 96.0
}

func createFont(px float64, weight int32) uintptr {
	face, _ := syscall.UTF16PtrFromString("Microsoft YaHei UI")
	h, _, _ := procCreateFontW.Call(
		uintptr(int32(-px)), // 负值表示字符高度，而非单元格高度
		0, 0, 0,
		uintptr(weight),
		0, 0, 0,
		1, // DEFAULT_CHARSET，中文正常
		0, 0,
		5, // CLEARTYPE_QUALITY
		0,
		uintptr(unsafe.Pointer(face)))
	return h
}

func showToast(device string) {
	s := uiScale()
	toastW = int32(380*s + 0.5)
	toastH = int32(88*s + 0.5)
	toastBarW = int32(4*s + 0.5)
	toastPad = int32(22*s + 0.5)
	toastYLabel = int32(16*s + 0.5)
	toastHLabel = int32(18*s + 0.5)
	toastYName = int32(38*s + 0.5)
	toastHName = int32(30*s + 0.5)

	toastLabelText, _ = syscall.UTF16FromString("已切换到")
	toastNameText, _ = syscall.UTF16FromString(device)

	toastFontLabel = createFont(12.5*s, 400)
	toastFontName = createFont(17*s, 600)
	toastBrushBg, _, _ = procCreateSolidBrush.Call(colorToastBg)
	toastBrushBar, _, _ = procCreateSolidBrush.Call(colorToastBar)
	defer func() {
		procDeleteObject.Call(toastFontLabel)
		procDeleteObject.Call(toastFontName)
		procDeleteObject.Call(toastBrushBg)
		procDeleteObject.Call(toastBrushBar)
	}()

	className, _ := syscall.UTF16PtrFromString("AudioSwitchToast")
	hInst, _, _ := procGetModuleHandleW.Call(0)
	wc := wndClassEx{
		lpfnWndProc:   toastWndProc,
		hInstance:     hInst,
		lpszClassName: className,
	}
	wc.cbSize = uint32(unsafe.Sizeof(wc))
	if r, _, _ := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return // 注册失败就安静跳过，切换本身已经成功，不该因此报错
	}

	var wa rect
	procSystemParametersInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&wa)), 0)
	if wa.right == 0 && wa.bottom == 0 {
		wa.right, wa.bottom = 1920, 1080
	}
	margin := int32(24*s + 0.5)
	x := wa.right - toastW - margin  // 贴工作区右边缘
	y := wa.bottom - toastH - margin // 贴任务栏上方

	hwnd, _, _ := procCreateWindowExW.Call(
		uintptr(wsExTopmost|wsExToolWindow|wsExNoActivate|wsExLayered),
		uintptr(unsafe.Pointer(className)),
		0,
		uintptr(wsPopup),
		uintptr(x), uintptr(y),
		uintptr(toastW), uintptr(toastH),
		0, 0, hInst, 0)
	if hwnd == 0 {
		return
	}

	procSetLayeredWindowAttribs.Call(hwnd, 0, toastAlpha, lwaAlpha)
	procShowWindow.Call(hwnd, swShowNoActivate)
	procUpdateWindow.Call(hwnd)

	// 到点自己发 WM_CLOSE，走正常的销毁流程，不做强制 TerminateProcess
	go func(h uintptr) {
		time.Sleep(toastHoldMs * time.Millisecond)
		procPostMessageW.Call(h, wmClose, 0, 0)
	}(hwnd)

	var m winMsg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 { // 0 = WM_QUIT，-1 = 出错
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// ---------- 主流程 ----------

func main() {
	// COM 单元按线程初始化，而 Go 的 goroutine 可能在系统调用后漂到别的线程，
	// 必须锁定在同一个 OS 线程上
	runtime.LockOSThread()
	enableDPIAwareness()

	listOnly := false
	for _, a := range os.Args[1:] {
		switch strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(a, "--"), "/")) {
		case "list", "l":
			listOnly = true
		}
	}

	// unsafe 代码一旦 panic 会直接静默退出，用户完全不知道发生了什么
	defer func() {
		if r := recover(); r != nil {
			messageBox(mbIconError, fmt.Sprintf("内部异常：%v\n\n如果反复出现，请把这张截图发给开发者。", r))
			os.Exit(70)
		}
	}()

	hr, _, _ := procCoInitializeEx.Call(0, COINITApartmentThread)
	if hr != 0 && hr != 1 { // S_OK=0，S_FALSE=1 表示已初始化
		fail(hrError("初始化 COM", hr))
		return
	}
	defer procCoUninitialize.Call()

	enumerator, err := coCreate(&CLSIDMMDeviceEnumerator, &IIDIMMDeviceEnumerator)
	if err != nil {
		fail(err)
		return
	}
	defer release(enumerator)

	devices, err := enumDevices(enumerator)
	if err != nil {
		fail(err)
		return
	}
	if len(devices) == 0 {
		fail(fmt.Errorf("没有找到启用中的音频输出设备"))
		return
	}

	if listOnly {
		showList(enumerator, devices)
		return
	}
	if len(devices) < 2 {
		fail(fmt.Errorf("当前只有 %d 个启用中的音频输出设备，无法切换", len(devices)))
		return
	}

	policy, err := coCreate(&CLSIDPolicyConfig, &IIDIPolicyConfig)
	if err != nil {
		fail(err)
		return
	}
	defer release(policy)

	current := defaultDeviceID(enumerator)
	currentIndex := -1
	for _, d := range devices {
		if d.ID == current {
			currentIndex = d.Index
			break
		}
	}

	// 当前设备不在启用列表（被拔出/禁用）时从第一个开始
	next := 0
	if currentIndex >= 0 {
		next = (currentIndex + 1) % len(devices)
	}
	target := devices[next]

	// 三个角色都设为同一设备，避免"通讯设备"仍停在旧设备
	for _, r := range allRoles {
		if hr := setDefault(policy, target.ID, r.id); hr != 0 {
			fail(hrError("切换默认设备（"+r.name+"）", hr))
			return
		}
	}

	// 设置接口不保证生效，回读校验，避免"看似成功但声音没变"
	failed := make([]string, 0, len(allRoles))
	for _, r := range allRoles {
		if got := defaultDeviceIDForRole(enumerator, r.id); got != target.ID {
			failed = append(failed, r.name)
		}
	}
	if len(failed) > 0 {
		messageBox(mbIconError, fmt.Sprintf(
			"已请求切换到「%s」，但 %s 未生效。\n\n"+
				"可能是设备被其他程序占用，或已在系统设置里被禁用。\n"+
				"可稍后重试，或到「设置 → 系统 → 声音」检查该设备。",
			target.Display, strings.Join(failed, "、")))
		os.Exit(2)
	}
	// 成功时在右下角提示 5 秒，然后自动退出；不产生控制台输出
	showToast(target.Display)
}

func showList(enumerator uintptr, devices []audioDevice) {
	current := defaultDeviceID(enumerator)
	nameOf := func(id string) string {
		for _, d := range devices {
			if d.ID == id {
				return d.Display
			}
		}
		return "(未知)"
	}

	var b strings.Builder
	b.WriteString("启用中的音频输出设备（按切换顺序）：\n\n")
	for _, d := range devices {
		mark := "    "
		if d.ID == current {
			mark = "  * "
		}
		fmt.Fprintf(&b, "%s%d. %s\n", mark, d.Index+1, d.Display)
	}
	fmt.Fprintf(&b, "\n当前默认设备：%s\n", nameOf(current))

	same := true
	for _, r := range allRoles {
		if defaultDeviceIDForRole(enumerator, r.id) != current {
			same = false
		}
	}
	if !same {
		b.WriteString("注意：控制台/多媒体/通讯 三个角色指向不同设备。\n")
	}
	messageBox(mbIconInfo, b.String())
}

func fail(err error) {
	messageBox(mbIconError, err.Error())
	os.Exit(1)
}

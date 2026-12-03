//go:build darwin

package main

import (
	"runtime"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// disableFontSmoothingByDefault 让应用默认不做 macOS 的「字体平滑」。
//
// macOS 的字体平滑会把笔画加粗，文字越亮加得越多。界面框架在系统设置开着时（默认就开着）
// 对所有文字都这样画，深色背景上的白字因此比 Ghostty 系终端粗出一半，密集的汉字看上去发糊；
// 设置里的「字体加粗平滑」只是把它推到最强，对本来就亮的字几乎没有区别。
//
// 这里把 AppleFontSmoothing = 0 登记成本应用的默认值，框架初始化文字引擎时读到它就不再平滑：
// 文字按字体本来的粗细画，「字体加粗平滑」成为唯一让终端文字变粗的开关。
// 登记的默认值优先级最低，用户用 defaults 给系统或本应用明确设过的值仍然算数。
// 必须在第一次画文字之前调用。
func disableFontSmoothingByDefault() {
	if _, err := purego.Dlopen("/System/Library/Frameworks/Foundation.framework/Foundation", purego.RTLD_GLOBAL|purego.RTLD_LAZY); err != nil {
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	sel := objc.RegisterName
	cls := func(name string) objc.ID { return objc.ID(objc.GetClass(name)) }
	if cls("NSUserDefaults") == 0 || cls("NSAutoreleasePool") == 0 {
		return
	}
	pool := cls("NSAutoreleasePool").Send(sel("new"))
	defer pool.Send(sel("drain"))

	const utf8 = 4 // NSUTF8StringEncoding
	name := "AppleFontSmoothing"
	key := cls("NSString").Send(sel("alloc")).Send(sel("initWithBytes:length:encoding:"),
		unsafe.Pointer(unsafe.StringData(name)), len(name), utf8)
	runtime.KeepAlive(name)
	defer key.Send(sel("release"))
	zero := cls("NSNumber").Send(sel("numberWithInt:"), 0)
	dict := cls("NSDictionary").Send(sel("dictionaryWithObject:forKey:"), zero, key)
	cls("NSUserDefaults").Send(sel("standardUserDefaults")).Send(sel("registerDefaults:"), dict)
}

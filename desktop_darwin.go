package main

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

func init() {
	// AppKit requires the original process thread for its event loop.
	runtime.LockOSThread()
}

func runDesktop(parent context.Context, runServer func(context.Context, desktopReady) error) error {
	if _, err := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_NOW|purego.RTLD_GLOBAL); err != nil {
		return fmt.Errorf("无法加载 macOS 应用组件: %w", err)
	}
	sel := objc.RegisterName
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(sel("new"))
	defer pool.Send(sel("drain"))
	app := objc.ID(objc.GetClass("NSApplication")).Send(sel("sharedApplication"))
	if app == 0 {
		return errors.New("无法创建 macOS 应用")
	}

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var show atomic.Pointer[func()]
	result := make(chan error, 1)
	stoppedEvent := sel("fanqieServerDidStop:")
	started, stopped, terminating := false, false, false
	const terminateNow, terminateLater uint = 1, 2
	class, err := objc.RegisterClass(
		"FanqieTXTApplicationDelegate", objc.GetClass("NSObject"), nil, nil,
		[]objc.MethodDef{
			{Cmd: sel("applicationDidFinishLaunching:"), Fn: func(self objc.ID, _ objc.SEL, _ objc.ID) {
				started = true
				go func() {
					result <- runServer(ctx, func(showDashboard func()) {
						show.Store(&showDashboard)
						showDashboard()
					})
					onAppKitMainThread(self, stoppedEvent)
				}()
			}},
			{Cmd: sel("applicationShouldHandleReopen:hasVisibleWindows:"), Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID, _ bool) bool {
				if open := show.Load(); open != nil && !terminating && !stopped {
					go (*open)()
				}
				return false // The dashboard opens in the default browser.
			}},
			{Cmd: sel("applicationShouldTerminate:"), Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID) uint {
				if !started || stopped {
					return terminateNow
				}
				terminating = true
				cancel()
				return terminateLater
			}},
			{Cmd: stoppedEvent, Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID) {
				stopped = true
				err := <-result
				if terminating {
					app.Send(sel("replyToApplicationShouldTerminate:"), true)
					return
				}
				if err != nil && !errors.Is(err, context.Canceled) {
					showStartupError(err)
				}
				app.Send(sel("terminate:"), objc.ID(0))
			}},
		},
	)
	if err != nil {
		return err
	}
	delegate := objc.ID(class).Send(sel("new"))
	defer delegate.Send(sel("release"))
	app.Send(sel("setDelegate:"), delegate)
	defer app.Send(sel("setDelegate:"), objc.ID(0))
	app.Send(sel("run"))
	return nil
}

func onAppKitMainThread(target objc.ID, method objc.SEL) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	sel := objc.RegisterName
	pool := objc.ID(objc.GetClass("NSAutoreleasePool")).Send(sel("new"))
	defer pool.Send(sel("drain"))
	modes := objc.ID(objc.GetClass("NSMutableArray")).Send(sel("array"))
	modes.Send(sel("addObject:"), nsString("NSDefaultRunLoopMode"))
	// AppKit switches to this mode while waiting for an asynchronous Quit reply.
	modes.Send(sel("addObject:"), nsString("NSModalPanelRunLoopMode"))
	target.Send(sel("performSelectorOnMainThread:withObject:waitUntilDone:modes:"), method, objc.ID(0), false, modes)
}

func nsString(value string) objc.ID {
	return objc.ID(objc.GetClass("NSString")).Send(objc.RegisterName("stringWithUTF8String:"), value)
}

func showStartupError(err error) {
	sel := objc.RegisterName
	alert := objc.ID(objc.GetClass("NSAlert")).Send(sel("new"))
	defer alert.Send(sel("release"))
	alert.Send(sel("setMessageText:"), nsString("FanqieTXT 无法启动"))
	alert.Send(sel("setInformativeText:"), nsString(err.Error()))
	alert.Send(sel("addButtonWithTitle:"), nsString("好"))
	alert.Send(sel("runModal"))
}

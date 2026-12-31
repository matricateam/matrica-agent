//go:build desktop && cgo

#import <AppKit/AppKit.h>
#import <WebKit/WebKit.h>
#include <dispatch/dispatch.h>
#include <signal.h>
#include <unistd.h>

@interface MatricaAppDelegate : NSObject <NSApplicationDelegate, WKNavigationDelegate>
@property(nonatomic, strong) NSURL *agentURL;
@property(nonatomic, strong) NSWindow *window;
@property(nonatomic) BOOL stopping;
@property(nonatomic) BOOL stopped;
@end

static void installMenu(void) {
    NSMenu *menu = [[NSMenu alloc] init];
    NSMenuItem *appItem = [[NSMenuItem alloc] init];
    NSMenu *appMenu = [[NSMenu alloc] init];
    [appMenu addItemWithTitle:@"خروج از Matrica Agent" action:@selector(terminate:) keyEquivalent:@"q"];
    appItem.submenu = appMenu;
    [menu addItem:appItem];

    NSMenuItem *editItem = [[NSMenuItem alloc] init];
    NSMenu *editMenu = [[NSMenu alloc] initWithTitle:@"ویرایش"];
    [editMenu addItemWithTitle:@"برش" action:@selector(cut:) keyEquivalent:@"x"];
    [editMenu addItemWithTitle:@"کپی" action:@selector(copy:) keyEquivalent:@"c"];
    [editMenu addItemWithTitle:@"چسباندن" action:@selector(paste:) keyEquivalent:@"v"];
    [editMenu addItemWithTitle:@"انتخاب همه" action:@selector(selectAll:) keyEquivalent:@"a"];
    editItem.submenu = editMenu;
    [menu addItem:editItem];
    NSApp.mainMenu = menu;
}

@implementation MatricaAppDelegate

- (void)applicationDidFinishLaunching:(NSNotification *)notification {
    installMenu();
    WKWebViewConfiguration *config = [[WKWebViewConfiguration alloc] init];
    config.websiteDataStore = [WKWebsiteDataStore nonPersistentDataStore];
    WKWebView *webView = [[WKWebView alloc] initWithFrame:NSZeroRect configuration:config];
    webView.navigationDelegate = self;

    const NSWindowStyleMask style = NSWindowStyleMaskTitled | NSWindowStyleMaskClosable |
        NSWindowStyleMaskMiniaturizable | NSWindowStyleMaskResizable;
    self.window = [[NSWindow alloc] initWithContentRect:NSMakeRect(0, 0, 820, 740)
        styleMask:style backing:NSBackingStoreBuffered defer:NO];
    self.window.releasedWhenClosed = NO;
    self.window.title = @"Matrica Agent";
    self.window.contentView = webView;
    [self.window center];
    [self.window makeKeyAndOrderFront:nil];
    [NSApp activateIgnoringOtherApps:YES];
    [webView loadRequest:[NSURLRequest requestWithURL:self.agentURL]];
}

- (void)webView:(WKWebView *)webView decidePolicyForNavigationAction:(WKNavigationAction *)action
    decisionHandler:(void (^)(WKNavigationActionPolicy))decisionHandler {
    BOOL localPage = action.targetFrame.isMainFrame && [action.request.URL isEqual:self.agentURL];
    decisionHandler(localPage ? WKNavigationActionPolicyAllow : WKNavigationActionPolicyCancel);
}

- (BOOL)applicationShouldHandleReopen:(NSApplication *)sender hasVisibleWindows:(BOOL)flag {
    if (self.window != nil) {
        if (self.window.isMiniaturized) {
            [self.window deminiaturize:nil];
        }
        [self.window makeKeyAndOrderFront:nil];
    }
    [NSApp activateIgnoringOtherApps:YES];
    return YES;
}

- (BOOL)applicationShouldTerminateAfterLastWindowClosed:(NSApplication *)application {
    return YES;
}

- (NSApplicationTerminateReply)applicationShouldTerminate:(NSApplication *)application {
    if (self.stopped) {
        return NSTerminateNow;
    }
    if (!self.stopping) {
        self.stopping = YES;
        // Go's signal context stops the server and waits for the tunnel to exit.
        kill(getpid(), SIGTERM);
    }
    return NSTerminateLater;
}

@end

void matricaRunDesktop(const char *url) {
    @autoreleasepool {
        NSApplication *app = [NSApplication sharedApplication];
        [app setActivationPolicy:NSApplicationActivationPolicyRegular];
        __attribute__((objc_precise_lifetime)) MatricaAppDelegate *delegate = [[MatricaAppDelegate alloc] init];
        delegate.agentURL = [NSURL URLWithString:[NSString stringWithUTF8String:url]];
        app.delegate = delegate;
        [app run];
        app.delegate = nil;
    }
}

void matricaActivateDesktop(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        MatricaAppDelegate *delegate = (MatricaAppDelegate *)NSApp.delegate;
        if (delegate.window != nil) {
            if (delegate.window.isMiniaturized) {
                [delegate.window deminiaturize:nil];
            }
            [delegate.window makeKeyAndOrderFront:nil];
        }
        [NSApp activateIgnoringOtherApps:YES];
    });
}

void matricaFinishDesktop(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        MatricaAppDelegate *delegate = (MatricaAppDelegate *)NSApp.delegate;
        delegate.stopped = YES;
        if (delegate.stopping) {
            [NSApp replyToApplicationShouldTerminate:YES];
        } else {
            [NSApp terminate:nil];
        }
    });
}

void matricaShowDesktopError(void) {
    @autoreleasepool {
        [NSApplication sharedApplication];
        [NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];
        NSAlert *alert = [[NSAlert alloc] init];
        alert.alertStyle = NSAlertStyleCritical;
        alert.messageText = @"رابط Matrica Agent باز نشد";
        alert.informativeText = @"برنامه را دوباره باز کنید. اگر مشکل تکرار شد، پارامترهای اجرا را بررسی کنید.";
        [alert addButtonWithTitle:@"تأیید"];
        [alert runModal];
    }
}

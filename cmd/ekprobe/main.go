//go:build darwin

// Command ekprobe is a diagnostic tool for inspecting EventKit state on
// the local machine. It prints the current authorization status,
// requests access (which may pop the system permission dialog), then
// dumps every calendar EventKit knows about with its source type so we
// can see why the wizard might not be matching.
//
// This is not part of the user-facing product; it exists to help debug
// "no Exchange/O365 calendars found" errors.
package main

/*
#cgo CFLAGS: -fobjc-arc -x objective-c
#cgo LDFLAGS: -framework EventKit -framework Foundation -Wl,-sectcreate,__TEXT,__info_plist,${SRCDIR}/../../pkg/eventkit/Info.plist

#include <stdlib.h>

typedef struct {
    char* identifier;
    char* title;
    char* sourceTitle;
    int   sourceType;
    int   allowsContentModifications;
} ProbeCalendar;

int  probe_authorization_status(void);
int  probe_request_access(double timeoutSeconds);
ProbeCalendar* probe_list_all(int* outCount);
void probe_free(ProbeCalendar* arr, int count);
*/
import "C"

import (
	"fmt"
	"os"
	"unsafe"
)

func main() {
	statusName := func(s int) string {
		switch s {
		case 0:
			return "NotDetermined"
		case 1:
			return "Restricted"
		case 2:
			return "Denied"
		case 3:
			return "FullAccess (or legacy Authorized)"
		case 4:
			return "WriteOnly"
		default:
			return fmt.Sprintf("unknown(%d)", s)
		}
	}

	fmt.Printf("Initial authorization status: %d (%s)\n",
		C.probe_authorization_status(), statusName(int(C.probe_authorization_status())))

	fmt.Println("Requesting access (may show a system prompt)...")
	granted := C.probe_request_access(C.double(30.0))
	fmt.Printf("RequestAccess returned: %d (%s)\n",
		granted, map[C.int]string{0: "denied or timed out", 1: "granted"}[granted])

	fmt.Printf("Post-request authorization status: %d (%s)\n\n",
		C.probe_authorization_status(), statusName(int(C.probe_authorization_status())))

	if granted == 0 {
		fmt.Fprintln(os.Stderr, "Access not granted — fix in System Settings → Privacy & Security → Calendars")
		os.Exit(1)
	}

	sourceTypeName := func(t int) string {
		switch t {
		case 0:
			return "Local"
		case 1:
			return "Exchange"
		case 2:
			return "CalDAV"
		case 3:
			return "MobileMe"
		case 4:
			return "Subscribed"
		case 5:
			return "Birthdays"
		default:
			return fmt.Sprintf("unknown(%d)", t)
		}
	}

	var n C.int
	cArr := C.probe_list_all(&n)
	if cArr == nil {
		fmt.Println("No calendars at all — that's unusual.")
		return
	}
	defer C.probe_free(cArr, n)

	count := int(n)
	cs := unsafe.Slice(cArr, count)
	fmt.Printf("Found %d total calendars:\n\n", count)
	for i, c := range cs {
		fmt.Printf("  [%d] title=%q\n", i, C.GoString(c.title))
		fmt.Printf("       sourceTitle=%q\n", C.GoString(c.sourceTitle))
		fmt.Printf("       sourceType=%d (%s)\n", int(c.sourceType), sourceTypeName(int(c.sourceType)))
		fmt.Printf("       identifier=%s\n", C.GoString(c.identifier))
		fmt.Printf("       writable=%v\n\n", c.allowsContentModifications != 0)
	}
}

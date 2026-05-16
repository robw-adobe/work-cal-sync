//go:build darwin

#import <EventKit/EventKit.h>
#import <Foundation/Foundation.h>

#include <stdlib.h>
#include <string.h>

typedef struct {
    char* identifier;
    char* title;
    char* sourceTitle;
    int   sourceType;
    int   allowsContentModifications;
} ProbeCalendar;

static EKEventStore* gStore = nil;
static EKEventStore* sharedStore(void) {
    static dispatch_once_t once;
    dispatch_once(&once, ^{ gStore = [[EKEventStore alloc] init]; });
    return gStore;
}

static char* dupStr(NSString* s) {
    const char* utf8 = (s != nil) ? [s UTF8String] : "";
    if (utf8 == NULL) utf8 = "";
    return strdup(utf8);
}

int probe_authorization_status(void) {
    return (int)[EKEventStore authorizationStatusForEntityType:EKEntityTypeEvent];
}

int probe_request_access(double timeoutSeconds) {
    EKEventStore* store = sharedStore();
    dispatch_semaphore_t sem = dispatch_semaphore_create(0);
    __block BOOL granted = NO;

    void (^completion)(BOOL, NSError*) = ^(BOOL g, NSError* err) {
        (void)err;
        granted = g;
        dispatch_semaphore_signal(sem);
    };

    SEL fullAccessSel = NSSelectorFromString(@"requestFullAccessToEventsWithCompletion:");
    if ([store respondsToSelector:fullAccessSel]) {
        typedef void (*Fn)(id, SEL, void(^)(BOOL, NSError*));
        IMP imp = [store methodForSelector:fullAccessSel];
        ((Fn)imp)(store, fullAccessSel, completion);
    } else {
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
        [store requestAccessToEntityType:EKEntityTypeEvent completion:completion];
#pragma clang diagnostic pop
    }

    dispatch_time_t deadline = dispatch_time(DISPATCH_TIME_NOW,
        (int64_t)(timeoutSeconds * (double)NSEC_PER_SEC));
    if (dispatch_semaphore_wait(sem, deadline) != 0) return 0;
    return granted ? 1 : 0;
}

ProbeCalendar* probe_list_all(int* outCount) {
    if (outCount) *outCount = 0;
    EKEventStore* store = sharedStore();
    NSArray<EKCalendar*>* cals = [store calendarsForEntityType:EKEntityTypeEvent];
    if (cals == nil || cals.count == 0) return NULL;

    NSUInteger n = cals.count;
    ProbeCalendar* arr = (ProbeCalendar*)calloc(n, sizeof(ProbeCalendar));
    if (!arr) return NULL;
    for (NSUInteger i = 0; i < n; i++) {
        EKCalendar* c = cals[i];
        arr[i].identifier = dupStr(c.calendarIdentifier);
        arr[i].title      = dupStr(c.title);
        arr[i].sourceTitle = dupStr(c.source ? c.source.title : @"");
        arr[i].sourceType  = c.source ? (int)c.source.sourceType : -1;
        arr[i].allowsContentModifications = c.allowsContentModifications ? 1 : 0;
    }
    if (outCount) *outCount = (int)n;
    return arr;
}

void probe_free(ProbeCalendar* arr, int count) {
    if (!arr) return;
    for (int i = 0; i < count; i++) {
        free(arr[i].identifier);
        free(arr[i].title);
        free(arr[i].sourceTitle);
    }
    free(arr);
}

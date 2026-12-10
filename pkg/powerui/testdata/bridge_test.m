// Production ObjC bridge with all system mutations replaced by in-memory fakes.
#import <Foundation/Foundation.h>
#include <notify.h>
#include <unistd.h>
#include <assert.h>

static NSMutableDictionary *prefs;
static int writes, notifications;
static BOOL flushOK=YES, notifyOK=YES;
static uid_t fakeUID=0;
static uint64_t overrideState;
static BOOL registerOK=YES, readStateOK=YES;
static int overrideReads, overrideCancels;
static NSInteger fakeMajor=27;
@interface FakeProcessInfo : NSObject
+ (instancetype)processInfo;
- (NSOperatingSystemVersion)operatingSystemVersion;
@end
@implementation FakeProcessInfo
+ (instancetype)processInfo { return [[[self alloc] init] autorelease]; }
- (NSOperatingSystemVersion)operatingSystemVersion {
    return (NSOperatingSystemVersion){fakeMajor, 0, 0};
}
@end
static uid_t test_geteuid(void) { return fakeUID; }
static void checkDomain(CFStringRef domain, CFStringRef user, CFStringRef host) {
    assert(CFEqual(domain,CFSTR("com.apple.smartcharging.topoffprotection")));
    assert(CFEqual(user,kCFPreferencesCurrentUser));
    assert(CFEqual(host,kCFPreferencesAnyHost));
}
static Boolean test_sync(CFStringRef domain, CFStringRef user, CFStringRef host) {
    checkDomain(domain,user,host); return flushOK;
}
static CFPropertyListRef test_copy(CFStringRef key, CFStringRef domain, CFStringRef user, CFStringRef host) {
    checkDomain(domain,user,host); return (CFPropertyListRef)[prefs[(NSString *)key] retain];
}
static void test_set(CFStringRef key, CFPropertyListRef value, CFStringRef domain, CFStringRef user, CFStringRef host) {
    checkDomain(domain,user,host); writes++; prefs[(NSString *)key]=(id)value;
}
static uint32_t test_notify(const char *name) {
    assert(strcmp(name,"com.apple.smartcharging.defaultschanged")==0);
    notifications++; return notifyOK ? NOTIFY_STATUS_OK : NOTIFY_STATUS_FAILED;
}
static uint32_t test_register_check(const char *name, int *token) {
    assert(strcmp(name,"com.apple.system.powersources.chargingtofulloverride")==0);
    *token=42;
    return registerOK ? NOTIFY_STATUS_OK : NOTIFY_STATUS_FAILED;
}
static uint32_t test_get_state(int token, uint64_t *state) {
    assert(token==42); overrideReads++; *state=overrideState;
    return readStateOK ? NOTIFY_STATUS_OK : NOTIFY_STATUS_FAILED;
}
static uint32_t test_cancel(int token) {
    assert(token==42); overrideCancels++; return NOTIFY_STATUS_OK;
}
#define geteuid test_geteuid
#define CFPreferencesSynchronize test_sync
#define CFPreferencesCopyValue test_copy
#define CFPreferencesSetValue test_set
#define notify_post test_notify
#define notify_register_check test_register_check
#define notify_get_state test_get_state
#define notify_cancel test_cancel
#define NSProcessInfo FakeProcessInfo
#include "../powerui.m"
#undef NSProcessInfo

@interface FakeClient : NSObject
@property BOOL fail;
@end
@implementation FakeClient
- (BOOL)enableMCL:(NSError **)error {
    if(self.fail) *error=[NSError errorWithDomain:@"test" code:1 userInfo:nil];
    return YES;
}
- (BOOL)disableMCL:(NSError **)error { return [self enableMCL:error]; }
- (BOOL)setMCLLimit:(unsigned char)limit error:(NSError **)error {
    (void)limit; return [self enableMCL:error];
}
@end

int main(void) { @autoreleasepool {
    prefs=[NSMutableDictionary dictionary];
    FakeClient *fake=[FakeClient new]; gClient=fake; gClientProbed=YES;
    char *error=NULL; int target=0,enabled=0;
    int active=-1;
    for(uint64_t state=0;state<=1;state++) {
        overrideState=state;
        assert(batt_powerui_full_charge_override(&active,&error)==0 && active==(int)state);
    }
    readStateOK=NO;
    assert(batt_powerui_full_charge_override(&active,&error)==-1);
    free(error); error=NULL;
    assert(overrideReads==3 && overrideCancels==3);
    registerOK=NO;
    assert(batt_powerui_full_charge_override(&active,&error)==-1);
    free(error); error=NULL;
    assert(overrideReads==3 && overrideCancels==3);
    assert(writes==0 && notifications==0);
    for(NSNumber *major in @[@13,@15,@26,@27,@28]) {
        fakeMajor=major.integerValue;
        assert(batt_powerui_custom_limits()==(fakeMajor==27));
        if(fakeMajor!=27) {
            assert(batt_powerui_write_preferences(55,&error)==-1);
            free(error); error=NULL;
            assert(writes==0 && notifications==0);
        }
    }
    fakeMajor=27;
    id unsupported=[NSObject new];
    gClient=unsupported;
    assert(!batt_powerui_custom_limits());
    assert(batt_powerui_write_preferences(55,&error)==-1);
    free(error); error=NULL;
    assert(writes==0 && notifications==0);
    gClient=fake; [unsupported release];
    assert(batt_powerui_get_preferences(&target,&enabled,&error)==0 && target==100 && !enabled);
    assert(batt_powerui_write_preferences(69,&error)==0);
    assert(writes==2 && notifications==1);
    assert(batt_powerui_get_preferences(&target,&enabled,&error)==0 && target==69 && enabled);
    // Exercise the actual ObjC bridge for all advertised exact targets,
    // including 55%, while keeping every OS side effect stubbed out.
    for(int requested=1;requested<100;requested++) {
        int beforeWrites=writes, beforeNotifications=notifications;
        assert(batt_powerui_write_preferences(requested,&error)==0);
        assert(writes==beforeWrites+2 && notifications==beforeNotifications+1);
        assert(batt_powerui_get_preferences(&target,&enabled,&error)==0);
        assert(enabled && target==requested);
    }
    for(id invalid in @[@69.5,@101,@0,@"69"]) {
        prefs[@"mclLimitValue"]=invalid;
        assert(batt_powerui_get_preferences(&target,&enabled,&error)==-1); free(error); error=NULL;
    }
    // macOS 27 writes MCLFeatureState 2 during a one-time full charge; it
    // overrides the limit and registers no target, so the read must succeed
    // and report "no active limit" rather than failing the whole daemon.
    prefs[@"mclLimitValue"]=@69; prefs[@"MCLFeatureState"]=@2;
    assert(batt_powerui_get_preferences(&target,&enabled,&error)==0 && !enabled && target==100);
    prefs[@"MCLFeatureState"]=@1; [prefs removeObjectForKey:@"mclLimitValue"];
    assert(batt_powerui_get_preferences(&target,&enabled,&error)==-1); free(error); error=NULL;
    fakeUID=501; int before=writes;
    assert(batt_powerui_write_preferences(60,&error)==-1 && writes==before); free(error); error=NULL;
    assert(batt_powerui_get_preferences(&target,&enabled,&error)==-1); free(error); error=NULL;
    fakeUID=0; flushOK=NO;
    assert(batt_powerui_write_preferences(60,&error)==-1 && writes==before); free(error); error=NULL;
    flushOK=YES; notifyOK=NO;
    assert(batt_powerui_write_preferences(60,&error)==-1); free(error); error=NULL;
    for(int n=0;n<=100;n+=100) {
        before=writes;
        assert(batt_powerui_write_preferences(n,&error)==-1 && writes==before); free(error); error=NULL;
    }
    fake.fail=YES;
    assert(batt_powerui_enable(&error)==-1); free(error); error=NULL;
    assert(batt_powerui_disable(&error)==-1); free(error); error=NULL;
    assert(batt_powerui_set_limit(80,&error)==-1); free(error); error=NULL;
    [fake release];
    puts("PASS: all exact targets 10-99, root domain, invalid preferences, notification failure, and XPC errors");
} return 0; }

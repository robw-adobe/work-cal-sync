INSTALL_DIR     := $(HOME)/bin
APP_INSTALL_DIR := $(HOME)/Applications

# CODESIGN_IDENTITY selects which keychain identity signs each .app
# bundle. A stable identity (anything other than the "-" ad-hoc
# sentinel) keeps TCC from treating each rebuild as a brand new app
# and re-prompting for Calendar access. Override on the command line
# for a different identity:
#   make app CODESIGN_IDENTITY="Apple Development: you@example.com (XXXXXXXXXX)"
CODESIGN_IDENTITY ?= $(shell security find-identity -p codesigning -v 2>/dev/null | awk -F'"' '/Apple Development/ {print $$2; exit}' | head -1)
ifeq ($(strip $(CODESIGN_IDENTITY)),)
CODESIGN_IDENTITY := -
endif

# Two CLIs share the build / bundle / install pattern. Each entry has:
#   * a BINARY name (matches both ./cmd/<name> and the produced binary)
#   * a BUNDLE_ID for codesign / TCC tracking
# All targets live at the top of this file so contributors don't need
# to read the recipes to understand what's available.
.PHONY: build install clean app install-app
.PHONY: build-work-cal-sync install-work-cal-sync app-work-cal-sync install-app-work-cal-sync
.PHONY: build-meeting-alerter install-meeting-alerter app-meeting-alerter install-app-meeting-alerter

# Aliases that match the pre-existing names for the work-cal-sync flow.
build:        build-work-cal-sync
install:      install-work-cal-sync
app:          app-work-cal-sync
install-app:  install-app-work-cal-sync

clean:
	rm -f work-cal-sync meeting-alerter
	rm -rf work-cal-sync.app meeting-alerter.app

# ── work-cal-sync ────────────────────────────────────────────────────

WCS_BUNDLE_ID := tel.dead.work-cal-sync

build-work-cal-sync:
	go build -o work-cal-sync ./cmd/work-cal-sync

install-work-cal-sync: build-work-cal-sync
	mkdir -p $(INSTALL_DIR)
	cp work-cal-sync $(INSTALL_DIR)/work-cal-sync

# Build the .app bundle. We cannot ship a bare binary because EventKit
# (Calendar access) requires the calling executable to live inside a
# proper bundle with an Info.plist declaring
# NSCalendarsFullAccessUsageDescription. The binary inside the bundle
# is the same one `make build` produces; it is still invoked from the
# CLI via its bundle path.
app-work-cal-sync: build-work-cal-sync
	rm -rf work-cal-sync.app
	mkdir -p work-cal-sync.app/Contents/MacOS
	cp work-cal-sync work-cal-sync.app/Contents/MacOS/work-cal-sync
	cp pkg/eventkit/Info.plist work-cal-sync.app/Contents/Info.plist
	printf 'APPL????' > work-cal-sync.app/Contents/PkgInfo
	codesign --force --sign "$(CODESIGN_IDENTITY)" --identifier $(WCS_BUNDLE_ID) work-cal-sync.app

install-app-work-cal-sync: app-work-cal-sync
	mkdir -p $(APP_INSTALL_DIR)
	rm -rf $(APP_INSTALL_DIR)/work-cal-sync.app
	cp -R work-cal-sync.app $(APP_INSTALL_DIR)/work-cal-sync.app

# ── meeting-alerter ───────────────────────────────────────────────────

MA_BUNDLE_ID := tel.dead.meeting-alerter

build-meeting-alerter:
	go build -o meeting-alerter ./cmd/meeting-alerter

install-meeting-alerter: build-meeting-alerter
	mkdir -p $(INSTALL_DIR)
	cp meeting-alerter $(INSTALL_DIR)/meeting-alerter

# Same Info.plist (NSCalendarsFullAccessUsageDescription) works for
# either bundle; the only difference for TCC is the bundle id, which
# the codesign --identifier flag overrides.
app-meeting-alerter: build-meeting-alerter
	rm -rf meeting-alerter.app
	mkdir -p meeting-alerter.app/Contents/MacOS
	cp meeting-alerter meeting-alerter.app/Contents/MacOS/meeting-alerter
	cp pkg/eventkit/Info.plist meeting-alerter.app/Contents/Info.plist
	# The shared Info.plist is authored for work-cal-sync; rewrite the
	# bundle-identity keys so this bundle is its own app from macOS's
	# perspective. Without this codesign reports Format=bundle (rather
	# than "app bundle") and Launch Services refuses to associate the
	# binary with Calendar permission grants.
	plutil -replace CFBundleExecutable -string meeting-alerter meeting-alerter.app/Contents/Info.plist
	plutil -replace CFBundleName -string meeting-alerter meeting-alerter.app/Contents/Info.plist
	plutil -replace CFBundleDisplayName -string meeting-alerter meeting-alerter.app/Contents/Info.plist
	plutil -replace CFBundleIdentifier -string $(MA_BUNDLE_ID) meeting-alerter.app/Contents/Info.plist
	printf 'APPL????' > meeting-alerter.app/Contents/PkgInfo
	codesign --force --sign "$(CODESIGN_IDENTITY)" --identifier $(MA_BUNDLE_ID) meeting-alerter.app

install-app-meeting-alerter: app-meeting-alerter
	mkdir -p $(APP_INSTALL_DIR)
	rm -rf $(APP_INSTALL_DIR)/meeting-alerter.app
	cp -R meeting-alerter.app $(APP_INSTALL_DIR)/meeting-alerter.app

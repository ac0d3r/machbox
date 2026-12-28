PRODUCT_NAME  := machbox
ENTITLEMENTS  := entitlements.plist
SIGN_IDENTITY := $(or $(SIGN_IDENTITY),-)
BINFILE       := bin/$(PRODUCT_NAME)
VERSION       := $(or $(VERSION),$(shell git describe --tags --always --dirty 2>/dev/null || echo dev))

# Suppress linker warning for duplicate objc libs (Xcode 15+).
export CGO_LDFLAGS := -Wl,-no_warn_duplicate_libraries

# Guest image
VOLUME_NAME   := MachboxGuest
GUEST_SRC     := guest-agent/build/dmg
GUEST_DMG     := guest-agent/guest.dmg
LINUX_SEED    := guest-agent/build/linux-seed.iso

# machbox assets
EMBED_DIR     := internal/assets/data

.PHONY: all build build-agent prepare-assets clean

all: build

build: prepare-assets
	CGO_ENABLED=1 GOOS=darwin go build -ldflags "-s -w -X main.Version=$(VERSION)" -trimpath -o "$(BINFILE)" main.go

	@test -f ${ENTITLEMENTS} || { echo "error: missing entitlements file: $@" >&2; exit 1; }

	codesign --force --sign "$(SIGN_IDENTITY)" \
		--entitlements "$(ENTITLEMENTS)" \
		--options runtime \
		"$(BINFILE)"

prepare-assets: build-agent
	@mkdir -p $(EMBED_DIR)
	@mv "$(GUEST_DMG)" $(EMBED_DIR)/
	@mv "$(LINUX_SEED)" $(EMBED_DIR)/

build-agent:
	rm -f $(GUEST_DMG)
	$(MAKE) -C guest-agent
	@if [ ! -f "$(GUEST_DMG)" ]; then \
		hdiutil create \
			-srcfolder "$(GUEST_SRC)" \
			-volname "$(VOLUME_NAME)" \
			-format UDRW \
			-o "$(GUEST_DMG)"; \
	fi

clean:
	rm -f $(BINFILE)
	rm -f $(GUEST_DMG)
	rm -rf $(EMBED_DIR)

	$(MAKE) -C guest-agent clean

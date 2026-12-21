# Copyright (C) 2025 Tommy van der Vorst
#
# This Source Code Form is subject to the terms of the Mozilla Public
# License, v. 2.0. If a copy of the MPL was not distributed with this file,
# You can obtain one at https://mozilla.org/MPL/2.0/.
.PHONY: lint format mac macos ios core clean build cleanup

build: macos ios

format: Sushitrain/*.swift
	swift format format -r -i .

lint: Sushitrain/*.swift
	swift format lint -r .

BUILD_DIR := $(CURDIR)/Build
DERIVED_DATA := $(BUILD_DIR)/DerivedData

# CI packages Build after removing the intermediate files.
cleanup:
	rm -rf "$(DERIVED_DATA)"

clean:
	rm -rf "$(BUILD_DIR)"
	cd SushitrainCore && make clean

core:
	cd SushitrainCore && make deps
	cd SushitrainCore && make

mac: macos

macos: SDK = macosx
macos: PLATFORM = macOS
ios: SDK = iphoneos
ios: PLATFORM = iOS

# Keep relative Xcode cache paths inside Build as well.
macos ios: core
	mkdir -p "$(DERIVED_DATA)/$@"
	cd "$(DERIVED_DATA)/$@" && xcodebuild \
		-project "$(CURDIR)/Sushitrain.xcodeproj" \
		-scheme "Synctrain release" \
		-derivedDataPath "$(DERIVED_DATA)/$@" \
		-archivePath "$(BUILD_DIR)/synctrain-$@.xcarchive" \
		-sdk $(SDK) \
		-configuration Release \
		-destination generic/platform=$(PLATFORM) \
		CACHE_ROOT="$(DERIVED_DATA)/$@/Cache" \
		CODE_SIGNING_REQUIRED=NO \
		CODE_SIGNING_ALLOWED=NO \
		archive

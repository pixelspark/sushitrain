#!/bin/sh
# Embed the current commit in the app bundle for both Xcode and command-line builds.
set -eu

commit=$(git -C "$SRCROOT" rev-parse --verify HEAD 2>/dev/null) || {
	printf '%s\n' 'warning: Git commit unavailable; omitting it from About.' >&2
	commit=""
}

if [ -n "$commit" ] && [ -n "$(git -C "$SRCROOT" status --porcelain --untracked-files=normal)" ]; then
	commit="${commit}+"
fi

resources="$TARGET_BUILD_DIR/$UNLOCALIZED_RESOURCES_FOLDER_PATH"
mkdir -p "$resources"
cat > "$resources/BuildInfo.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>GitCommit</key>
	<string>$commit</string>
</dict>
</plist>
EOF

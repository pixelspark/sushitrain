# Building Synctrain

For routine app checks, use the shared `Synctrain` scheme with Xcode's default
build and cache locations so incremental builds reuse the developer's work.
From the repository root, run

```sh
xcodebuild -project Sushitrain.xcodeproj -scheme Synctrain -configuration Debug -destination 'platform=macOS' build
```

For iOS, use `-destination 'generic/platform=iOS Simulator'`. Xcode builds
the Go framework as a dependency.

If the sandbox restricts access to Xcode's normal caches or DerivedData,
request permission to run the build with that access. Avoid `clean`,
`-derivedDataPath`, and custom build or cache paths for routine checks.
Use the root Makefile for release archives or when testing the Makefile itself.

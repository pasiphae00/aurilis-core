// swift-tools-version:6.0
import PackageDescription

// Builds with Command Line Tools alone; Xcode isn't needed.
let v5: [SwiftSetting] = [.swiftLanguageMode(.v5)]

let package = Package(
    name: "AurilisDash",
    platforms: [.macOS(.v14)],
    targets: [
        // The control-socket client (RFC 0007). No UI, so other Mac programs can use it.
        .target(name: "AurilisKit", swiftSettings: v5),
        .executableTarget(name: "AurilisDash", dependencies: ["AurilisKit"], swiftSettings: v5),
        // Checks for AurilisKit. Swift Testing needs Xcode, so this is a plain executable.
        .executableTarget(name: "kitcheck", dependencies: ["AurilisKit"], swiftSettings: v5),
    ]
)

// swift-tools-version:6.0
import PackageDescription

let package = Package(
    name: "Termvim",
    platforms: [.macOS(.v14)],
    products: [
        .executable(name: "Termvim", targets: ["TermvimApp"]),
        .library(name: "TermvimKit", targets: ["TermvimKit"]),
    ],
    dependencies: [
        // Pinned: SwiftTerm's API moves quickly between releases.
        .package(url: "https://github.com/migueldeicaza/SwiftTerm.git", exact: "1.99.6"),
    ],
    targets: [
        // Core protocol, IPC client, core process supervision and Keychain
        // access. No UI dependencies so it can be unit tested headlessly.
        .target(
            name: "TermvimKit",
            path: "Sources/TermvimKit",
            swiftSettings: [.swiftLanguageMode(.v5)]
        ),
        .executableTarget(
            name: "TermvimApp",
            dependencies: [
                "TermvimKit",
                .product(name: "SwiftTerm", package: "SwiftTerm"),
            ],
            path: "Sources/TermvimApp",
            swiftSettings: [.swiftLanguageMode(.v5)]
        ),
        .testTarget(
            name: "TermvimKitTests",
            dependencies: ["TermvimKit"],
            path: "Tests/TermvimKitTests",
            swiftSettings: [.swiftLanguageMode(.v5)]
        ),
    ]
)

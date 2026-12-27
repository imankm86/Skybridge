// swift-tools-version: 5.9
import PackageDescription

let package = Package(
    name: "SkyBridgeMenu",
    platforms: [.macOS(.v13)],
    products: [
        .executable(name: "SkyBridgeMenu", targets: ["SkyBridgeMenu"])
    ],
    targets: [
        .executableTarget(
            name: "SkyBridgeMenu",
            path: "Sources"
        )
    ]
)

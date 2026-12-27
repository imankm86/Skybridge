import AppKit
import Combine
import SwiftUI

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate, NSPopoverDelegate, NSMenuDelegate {
    let store = BridgeStore()

    private var statusItem: NSStatusItem!
    private var popover: NSPopover!
    private var cancellables: Set<AnyCancellable> = []
    private var outsideClickMonitor: Any?

    func applicationDidFinishLaunching(_ notification: Notification) {
        NSApp.setActivationPolicy(.accessory)

        statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
        if let button = statusItem.button {
            button.target = self
            button.action = #selector(handleStatusBarClick(_:))
            button.sendAction(on: [.leftMouseUp, .rightMouseUp])
            updateStatusIcon()
        }

        let hosting = NSHostingController(rootView: PopoverContentView(store: store))
        hosting.sizingOptions = [.preferredContentSize]

        popover = NSPopover()
        popover.behavior = .transient
        popover.animates = true
        popover.delegate = self
        popover.contentViewController = hosting

        store.$status
            .receive(on: RunLoop.main)
            .sink { [weak self] _ in self?.updateStatusIcon() }
            .store(in: &cancellables)

        store.$localUSB
            .receive(on: RunLoop.main)
            .sink { [weak self] _ in self?.updateStatusIcon() }
            .store(in: &cancellables)

        store.$daemonOffline
            .receive(on: RunLoop.main)
            .sink { [weak self] _ in self?.updateStatusIcon() }
            .store(in: &cancellables)
    }

    private func updateStatusIcon() {
        guard let button = statusItem?.button else { return }
        let symbolName = store.iconName
        let image = NSImage(systemSymbolName: symbolName, accessibilityDescription: "SkyBridge")
            ?? NSImage(systemSymbolName: "airplane", accessibilityDescription: "SkyBridge")
        image?.isTemplate = true
        button.image = image
    }

    @objc private func handleStatusBarClick(_ sender: NSStatusBarButton) {
        guard let event = NSApp.currentEvent else {
            togglePopover(sender)
            return
        }
        if event.type == .rightMouseUp || event.modifierFlags.contains(.control) {
            showContextMenu(sender)
        } else {
            togglePopover(sender)
        }
    }

    private func togglePopover(_ sender: NSStatusBarButton) {
        if popover.isShown {
            closePopover()
        } else {
            openPopover(sender)
        }
    }

    private func openPopover(_ button: NSStatusBarButton) {
        store.refresh()
        popover.show(relativeTo: button.bounds, of: button, preferredEdge: .minY)
        popover.contentViewController?.view.window?.makeKey()
        installOutsideClickMonitor()
    }

    private func closePopover() {
        popover.performClose(nil)
        removeOutsideClickMonitor()
    }

    func popoverDidClose(_ notification: Notification) {
        removeOutsideClickMonitor()
    }

    private func installOutsideClickMonitor() {
        removeOutsideClickMonitor()
        outsideClickMonitor = NSEvent.addGlobalMonitorForEvents(matching: [.leftMouseDown, .rightMouseDown]) { [weak self] _ in
            Task { @MainActor in
                if self?.popover.isShown == true {
                    self?.closePopover()
                }
            }
        }
    }

    private func removeOutsideClickMonitor() {
        if let monitor = outsideClickMonitor {
            NSEvent.removeMonitor(monitor)
            outsideClickMonitor = nil
        }
    }

    // MARK: - Right-Click Context Menu

    private func showContextMenu(_ button: NSStatusBarButton) {
        if popover.isShown {
            closePopover()
        }

        let menu = NSMenu()
        menu.delegate = self
        menu.autoenablesItems = false

        // Status header
        let statusHeader = NSMenuItem(title: menuStatusSummary, action: nil, keyEquivalent: "")
        statusHeader.isEnabled = false
        menu.addItem(statusHeader)
        menu.addItem(.separator())

        let isEnabled = store.status?.enabled ?? false
        let offline = store.daemonOffline

        // Start Sharing
        let startItem = NSMenuItem(title: "Start Sharing", action: #selector(menuStartSharing), keyEquivalent: "")
        startItem.target = self
        startItem.image = NSImage(systemSymbolName: "play.fill", accessibilityDescription: nil)
        startItem.isEnabled = !offline && !isEnabled
        menu.addItem(startItem)

        // Stop Sharing
        let stopItem = NSMenuItem(title: "Stop Sharing", action: #selector(menuStopSharing), keyEquivalent: "")
        stopItem.target = self
        stopItem.image = NSImage(systemSymbolName: "stop.fill", accessibilityDescription: nil)
        stopItem.isEnabled = !offline && isEnabled
        menu.addItem(stopItem)

        // Check USB
        let checkItem = NSMenuItem(title: "Check USB", action: #selector(menuCheckUSB), keyEquivalent: "")
        checkItem.target = self
        checkItem.image = NSImage(systemSymbolName: "arrow.clockwise", accessibilityDescription: nil)
        checkItem.isEnabled = !store.isCheckingUSB
        menu.addItem(checkItem)

        menu.addItem(.separator())

        // Direction quick switch
        let phoneToMac = store.isPhoneToMac
        let macToPhoneItem = NSMenuItem(title: "Mac → iPhone (Share Mac Wi-Fi)", action: #selector(menuDirMacToPhone), keyEquivalent: "")
        macToPhoneItem.target = self
        macToPhoneItem.state = phoneToMac ? .off : .on
        macToPhoneItem.isEnabled = !offline
        menu.addItem(macToPhoneItem)

        let phoneToMacItem = NSMenuItem(title: "iPhone → Mac (Use iPhone Wi-Fi)", action: #selector(menuDirPhoneToMac), keyEquivalent: "")
        phoneToMacItem.target = self
        phoneToMacItem.state = phoneToMac ? .on : .off
        phoneToMacItem.isEnabled = !offline
        menu.addItem(phoneToMacItem)

        menu.addItem(.separator())

        // Auto-Share toggle
        let autoOn = store.status?.auto_start ?? false
        let autoItem = NSMenuItem(title: "Auto-Share on Plug-In", action: #selector(menuToggleAutoShare), keyEquivalent: "")
        autoItem.target = self
        autoItem.state = autoOn ? .on : .off
        autoItem.isEnabled = !offline
        menu.addItem(autoItem)

        // Open full Control Center popover
        let openItem = NSMenuItem(title: "Open SkyBridge…", action: #selector(menuOpenPopover), keyEquivalent: "")
        openItem.target = self
        menu.addItem(openItem)

        menu.addItem(.separator())

        // Quit
        let quitItem = NSMenuItem(title: "Quit SkyBridge", action: #selector(menuQuit), keyEquivalent: "q")
        quitItem.target = self
        menu.addItem(quitItem)

        statusItem.menu = menu
        button.performClick(nil)
        statusItem.menu = nil
    }

    func menuDidClose(_ menu: NSMenu) {
        statusItem.menu = nil
    }

    private var menuStatusSummary: String {
        if store.daemonOffline {
            return "SkyBridge — Background Agent Offline"
        }
        if store.hasUSBConflict {
            return "SkyBridge — Personal Hotspot Conflict"
        }
        if store.isSharingActive {
            if store.isPhoneToMac {
                return "SkyBridge — Live (iPhone → Mac)"
            }
            let count = store.connectedDeviceCount
            if count > 1 {
                return "SkyBridge — Live (\(count) Devices)"
            }
            return "SkyBridge — Live (TTL 64)"
        }
        if store.status?.state == "waiting_phone_proxy" {
            return "SkyBridge — Open iPhone Relay (:\(store.phoneProxyPort))"
        }
        if store.status?.enabled == true {
            return "SkyBridge — Waiting for USB…"
        }
        let count = store.connectedDeviceCount
        if count > 1 {
            return "SkyBridge — Off (\(count) Devices Ready)"
        }
        if count == 1 {
            return "SkyBridge — Off (iPhone Ready)"
        }
        return "SkyBridge — Off (No iPhone)"
    }

    @objc private func menuStartSharing() {
        store.setSharing(true)
    }

    @objc private func menuStopSharing() {
        store.setSharing(false)
    }

    @objc private func menuCheckUSB() {
        store.checkUSBNow()
    }

    @objc private func menuToggleAutoShare() {
        let current = store.status?.auto_start ?? false
        store.setAutoStart(!current)
    }

    @objc private func menuDirMacToPhone() {
        store.setDirection("mac-to-phone")
    }

    @objc private func menuDirPhoneToMac() {
        store.setDirection("phone-to-mac")
    }

    @objc private func menuOpenPopover() {
        if let button = statusItem?.button {
            openPopover(button)
        }
    }

    @objc private func menuQuit() {
        NSApplication.shared.terminate(nil)
    }
}

// De app op de iPhone. Hij rekent alleen; alles wordt vanaf de laptop bediend, via de kabel.
import SwiftUI
import UIKit
import os

let POORT: Int32 = 8787

/// Gegevens die alleen op de hoofdthread te lezen zijn, klaargezet voor de besturing.
final class Toestel {
    static let gedeeld = Toestel()
    private let slot = NSLock()
    private var accu = -1, laadt = false, ios = ""

    @MainActor func ververs() {
        UIDevice.current.isBatteryMonitoringEnabled = true
        let a = Int(UIDevice.current.batteryLevel * 100), l = UIDevice.current.batteryState != .unplugged, v = UIDevice.current.systemVersion
        slot.lock(); accu = a; laadt = l; ios = v; slot.unlock()
    }

    static let model: String = {
        var u = utsname(); uname(&u)
        return withUnsafeBytes(of: &u.machine) { String(decoding: $0.prefix { $0 != 0 }, as: UTF8.self) }
    }()

    var json: String {
        slot.lock(); let a = accu, l = laadt, v = ios; slot.unlock()
        let d: [String: Any] = ["name": Toestel.model, "ios": v, "battery": a, "charging": l,
                                "memory": ProcessInfo.processInfo.physicalMemory, "available": os_proc_available_memory(),
                                "thermal": ProcessInfo.processInfo.thermalState.rawValue, "cores": ProcessInfo.processInfo.activeProcessorCount]
        return Toestel.tekst(d)
    }

    static func tekst(_ d: [String: Any]) -> String {
        guard let x = try? JSONSerialization.data(withJSONObject: d) else { return "{}" }
        return String(decoding: x, as: UTF8.self)
    }
}

func startKern() -> Bool {
    let basis = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0].appendingPathComponent("werkpaard", isDirectory: true)
    try? FileManager.default.createDirectory(at: basis, withIntermediateDirectories: true)
    var map = basis, w = URLResourceValues()
    w.isExcludedFromBackup = true   // gigabytes aan modellen horen niet in iCloud
    try? map.setResourceValues(w)
    var p = tw_platform()
    p.info = { strdup(Toestel.gedeeld.json) }
    p.bandwidth = { strdup(Meter.meet()) }
    p.image = { j in if let j { Beeld.gedeeld.maak(String(cString: j)) } }
    p.image_stop = { Beeld.gedeeld.stop() }
    p.image_unload = { Beeld.gedeeld.ruimOp() }
    return tw_start(basis.path, POORT, &p) == 0
}

@main struct WerkpaardApp: App {
    @State private var gestart = startKern()
    @Environment(\.scenePhase) private var fase
    var body: some Scene {
        WindowGroup { Scherm(gestart: gestart).preferredColorScheme(.dark).statusBarHidden() }
            .onChange(of: fase) { _, nieuw in if nieuw == .active { tw_wake() } }
    }
}

struct Status: Decodable {
    struct LLM: Decodable { struct O: Decodable { var model: String? }; var state: String; var options: O?; var error: String }
    struct Image: Decodable { var state: String; var step: Int; var steps: Int }
    struct Device: Decodable { var thermal: Int?; var battery: Int? }
    var llm: LLM, image: Image, device: Device
}

struct Scherm: View {
    let gestart: Bool
    @State private var status: Status?
    @State private var laatst = Date()
    @State private var donker = false
    @State private var helder = UIScreen.main.brightness
    private let klok = Timer.publish(every: 2, on: .main, in: .common).autoconnect()

    private var regel: String {
        guard gestart else { return "De besturing start niet. Sluit de app en open hem opnieuw." }
        guard let s = status else { return "Start op" }
        if s.image.state == "bezig" { return s.image.step == 0 ? "Beeldmodel laden" : "Afbeelding, stap \(s.image.step) van \(s.image.steps)" }
        switch s.llm.state {
        case "klaar": return s.llm.options?.model ?? "Model geladen"
        case "laden": return "Model laden"
        default: return "Klaar voor de laptop"
        }
    }

    var body: some View {
        ZStack {
            Color.black.ignoresSafeArea()
            VStack(alignment: .leading, spacing: 14) {
                Text("werkpaard").font(.system(size: 34, design: .monospaced))
                Text(regel).font(.system(.body, design: .monospaced))
                if let f = status?.llm.error, !f.isEmpty { Text(f).font(.system(.footnote, design: .monospaced)).foregroundStyle(.orange) }
                if (status?.device.thermal ?? 0) >= 2 { Text("Warm: iOS remt de chip af. Haal het hoesje eraf of zet er een ventilator op.").font(.footnote).foregroundStyle(.orange) }
                Spacer()
                Text("Laat deze app open en de kabel erin. Het scherm dimt vanzelf.").font(.footnote).foregroundStyle(.secondary)
            }
            .padding(28).frame(maxWidth: .infinity, alignment: .leading).opacity(donker ? 0.12 : 1)
        }
        .contentShape(Rectangle())
        .onTapGesture { laatst = Date(); licht() }
        .onAppear { UIApplication.shared.isIdleTimerDisabled = true; Toestel.gedeeld.ververs() }
        .onReceive(klok) { _ in
            Toestel.gedeeld.ververs()
            if let c = tw_status() { status = try? JSONDecoder().decode(Status.self, from: Data(String(cString: c).utf8)); free(c) }
            if !donker && Date().timeIntervalSince(laatst) > 45 { helder = UIScreen.main.brightness; UIScreen.main.brightness = 0; donker = true }
        }
        .onReceive(NotificationCenter.default.publisher(for: UIApplication.willResignActiveNotification)) { _ in licht() }
        .onReceive(NotificationCenter.default.publisher(for: UIApplication.didBecomeActiveNotification)) { _ in laatst = Date(); UIApplication.shared.isIdleTimerDisabled = true }
    }

    private func licht() { if donker { UIScreen.main.brightness = helder; donker = false } }
}

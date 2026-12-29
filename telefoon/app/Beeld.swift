// Afbeeldingen maken met Core ML. Dit deel draait op de Neural Engine, die voor taalmodellen stil blijft staan.
import CoreML
import Foundation
import ImageIO
import StableDiffusion
import UniformTypeIdentifiers
import os

final class Beeld {
    static let gedeeld = Beeld()
    private let rij = DispatchQueue(label: "beeld", qos: .userInitiated)
    private let slot = NSLock()
    private var afbreken = false
    private var pijp: StableDiffusionPipeline?
    private var geladen = ""

    private struct Opdracht: Decodable {
        var dir, prompt, negative, units: String
        var steps: Int, seed: UInt32, guidance: Float
    }
    private struct Fout: LocalizedError { let errorDescription: String? }

    func stop() { slot.lock(); afbreken = true; slot.unlock() }
    private var moetStoppen: Bool { slot.lock(); defer { slot.unlock() }; return afbreken }

    /// Wacht op de lopende afbeelding en geeft daarna het geheugen vrij.
    func ruimOp() { stop(); rij.sync { pijp?.unloadResources(); pijp = nil; geladen = "" } }

    func maak(_ json: String) {
        rij.async { [self] in
            slot.lock(); afbreken = false; slot.unlock()
            do {
                let o = try JSONDecoder().decode(Opdracht.self, from: Data(json.utf8)), begin = Date()
                try laad(o)
                let png = try autoreleasepool { try teken(o) }
                png.withUnsafeBytes { tw_image_done($0.bindMemory(to: UInt8.self).baseAddress, Int64(png.count), Date().timeIntervalSince(begin)) }
            } catch {
                pijp?.unloadResources(); pijp = nil; geladen = ""
                tw_image_failed(error.localizedDescription)
            }
        }
    }

    private func laad(_ o: Opdracht) throws {
        let sleutel = o.dir + o.units
        if geladen == sleutel, pijp != nil { return }
        pijp?.unloadResources(); pijp = nil
        let c = MLModelConfiguration()
        c.computeUnits = o.units == "gpu" ? .cpuAndGPU : o.units == "alles" ? .all : .cpuAndNeuralEngine
        // Met genoeg geheugen blijft alles geladen; dat scheelt seconden per afbeelding.
        let krap = os_proc_available_memory() < 2_200_000_000
        let p = try StableDiffusionPipeline(resourcesAt: URL(fileURLWithPath: o.dir), controlNet: [], configuration: c, reduceMemory: krap)
        try p.loadResources()
        pijp = p; geladen = sleutel
    }

    private func teken(_ o: Opdracht) throws -> Data {
        guard let pijp else { throw Fout(errorDescription: "Het beeldmodel is niet geladen.") }
        var c = PipelineConfiguration(prompt: o.prompt)
        c.negativePrompt = o.negative; c.stepCount = o.steps; c.seed = o.seed; c.guidanceScale = o.guidance
        c.schedulerType = .dpmSolverMultistepScheduler
        let beelden = try pijp.generateImages(configuration: c) { v in
            tw_image_progress(Int32(v.step + 1), Int32(v.stepCount))
            return !self.moetStoppen
        }
        if moetStoppen { throw Fout(errorDescription: "Gestopt") }
        guard let eerste = beelden.first, let beeld = eerste else { throw Fout(errorDescription: "Het ingebouwde filter van Stable Diffusion hield deze afbeelding tegen. Pas de beschrijving aan.") }
        let data = NSMutableData()
        guard let d = CGImageDestinationCreateWithData(data, UTType.png.identifier as CFString, 1, nil) else { throw Fout(errorDescription: "Opslaan mislukte.") }
        CGImageDestinationAddImage(d, beeld, nil)
        guard CGImageDestinationFinalize(d) else { throw Fout(errorDescription: "Opslaan mislukte.") }
        return data as Data
    }
}

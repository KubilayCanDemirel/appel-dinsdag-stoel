// Meet hoe snel de GPU echt uit het geheugen kan lezen. Dat is het plafond voor het schrijven van tekst.
import Foundation
import Metal

enum Meter {
    private static let bron = """
    #include <metal_stdlib>
    using namespace metal;
    kernel void lees(device const float4 * b [[buffer(0)]], device float4 * uit [[buffer(1)]], constant uint & per [[buffer(2)]], uint id [[thread_position_in_grid]]) {
        float4 s = 0;
        device const float4 * p = b + ulong(id) * per;
        for (uint i = 0; i < per; i++) s += p[i];
        uit[id] = s;
    }
    """

    static func meet() -> String {
        do { return Toestel.tekst(["gpu": try gpu()]) } catch { return Toestel.tekst(["error": "\(error)"]) }
    }

    struct Fout: Error { let wat: String }

    private static func gpu() throws -> Double {
        let bytes = 256 << 20, draden = 32768, rondes = 12
        guard let dev = MTLCreateSystemDefaultDevice(), let rij = dev.makeCommandQueue(),
              let b = dev.makeBuffer(length: bytes, options: .storageModeShared),
              let uit = dev.makeBuffer(length: draden * 16, options: .storageModePrivate) else { throw Fout(wat: "geen GPU of te weinig geheugen") }
        memset(b.contents(), 1, bytes)   // echt geheugen laten toewijzen
        let pijp = try dev.makeComputePipelineState(function: dev.makeLibrary(source: bron, options: nil).makeFunction(name: "lees")!)
        var per = UInt32(bytes / 16 / draden), beste = 0.0
        for _ in 0..<4 {
            guard let cb = rij.makeCommandBuffer(), let e = cb.makeComputeCommandEncoder() else { throw Fout(wat: "GPU bezet") }
            e.setComputePipelineState(pijp); e.setBuffer(b, offset: 0, index: 0); e.setBuffer(uit, offset: 0, index: 1); e.setBytes(&per, length: 4, index: 2)
            for _ in 0..<rondes { e.dispatchThreads(MTLSize(width: draden, height: 1, depth: 1), threadsPerThreadgroup: MTLSize(width: min(64, pijp.maxTotalThreadsPerThreadgroup), height: 1, depth: 1)) }
            e.endEncoding(); cb.commit(); cb.waitUntilCompleted()
            if let f = cb.error { throw f }
            beste = max(beste, Double(bytes * rondes) / (cb.gpuEndTime - cb.gpuStartTime) / 1e9)
        }
        return beste
    }
}

import Darwin
import Dispatch
import Foundation
import SystemExtensions

enum TunnelActivationError: LocalizedError {
    case failed, rebootRequired

    var errorDescription: String? {
        switch self {
        case .failed: "macOS did not activate the Oretrace system extension"
        case .rebootRequired: "macOS scheduled Oretrace extension activation for the next reboot"
        }
    }
}

final class TunnelActivation: NSObject, OSSystemExtensionRequestDelegate, @unchecked Sendable {
    private var completion: CheckedContinuation<Void, Error>?

    func activate(providerID: String) async throws {
        try await withCheckedThrowingContinuation { (completion: CheckedContinuation<Void, Error>) in
            DispatchQueue.main.async {
                self.completion = completion
                let request = OSSystemExtensionRequest.activationRequest(
                    forExtensionWithIdentifier: providerID, queue: .main
                )
                request.delegate = self
                OSSystemExtensionManager.shared.submitRequest(request)
            }
        }
    }

    func requestNeedsUserApproval(_ request: OSSystemExtensionRequest) {
        FileHandle.standardError.write(Data("macOS is waiting for approval of the Oretrace system extension\n".utf8))
    }

    func request(
        _ request: OSSystemExtensionRequest,
        actionForReplacingExtension existing: OSSystemExtensionProperties,
        withExtension replacement: OSSystemExtensionProperties
    ) -> OSSystemExtensionRequest.ReplacementAction {
        .cancel
    }

    func request(_ request: OSSystemExtensionRequest, didFinishWithResult result: OSSystemExtensionRequest.Result) {
        finish(result == .completed ? .success(()) : .failure(TunnelActivationError.rebootRequired))
    }

    func request(_ request: OSSystemExtensionRequest, didFailWithError error: Error) {
        finish(.failure(TunnelActivationError.failed))
    }

    private func finish(_ result: Result<Void, Error>) {
        let callback = completion
        completion = nil
        callback?.resume(with: result)
    }
}

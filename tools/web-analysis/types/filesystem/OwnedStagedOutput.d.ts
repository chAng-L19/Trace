// REA 6.4.0 (MIT), src/filesystem/OwnedStagedOutput.ts; pinned in UPSTREAM.json.
// Only the close contract used by ArtifactResourceScope; no staged output implementation.

export interface OwnedStagedOutput {
  close(): Promise<void>;
}

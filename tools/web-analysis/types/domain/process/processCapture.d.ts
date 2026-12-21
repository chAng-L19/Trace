// REA 6.4.0 (MIT), src/domain/process/processCapture.ts; pinned in UPSTREAM.json.
// Only the cleanup record shape used by error projection; no process capture implementation.

/** An unrelated process left untouched because its ownership is unknown. */
export interface UnverifiedCleanupProcess {
  readonly pid: number;
  readonly reason: string;
}

/** A resource cleanup result retained when observations cannot be verified. */
export interface ProcessCaptureResourceCleanup {
  readonly state: "cleaned" | "failed" | "unverified" | "not_required";
  readonly reason: string | null;
  readonly unverified_processes?:
    | readonly UnverifiedCleanupProcess[]
    | undefined;
}

export interface ProcessCaptureCleanupReport {
  readonly owned_process_group: ProcessCaptureResourceCleanup;
  readonly terminal_renderer: ProcessCaptureResourceCleanup;
  readonly temporary_root: ProcessCaptureResourceCleanup;
}

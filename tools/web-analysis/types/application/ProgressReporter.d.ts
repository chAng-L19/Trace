// REA 6.4.0 (MIT), src/application/ProgressReporter.ts; pinned in UPSTREAM.json.
// Type-only progress contract; no REA reporter implementation.

/** Provider-neutral progress observation for one ordinary request. */
export interface ProgressUpdate {
  readonly phase: string;
  readonly completed: number;
  readonly total: number | null;
  readonly message: string;
  readonly terminal?: boolean;
}

/** Progress boundary shared by CLI, MCP, application workflows, and providers. */
export interface ProgressReporter {
  report(update: ProgressUpdate): Promise<void>;
}

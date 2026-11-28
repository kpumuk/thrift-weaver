export type WorkspaceIndexArgs = {
  indexWorkers: number;
  maxFiles: number;
  maxFileSizeMiB: number;
};

// buildServerArgs appends thriftls flags for workspace settings that differ
// from the server default (0).
export function buildServerArgs(serverArgs: string[], workspace: WorkspaceIndexArgs): string[] {
  const args = [...serverArgs];
  if (workspace.indexWorkers > 0) {
    args.push(`--workspace-index-workers=${Math.trunc(workspace.indexWorkers)}`);
  }
  if (workspace.maxFiles > 0) {
    args.push(`--workspace-max-files=${Math.trunc(workspace.maxFiles)}`);
  }
  const maxFileBytes = Math.trunc(workspace.maxFileSizeMiB * 1024 * 1024);
  if (maxFileBytes > 0) {
    args.push(`--workspace-max-file-bytes=${maxFileBytes}`);
  }
  return args;
}

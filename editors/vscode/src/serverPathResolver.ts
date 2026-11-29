export type ServerPathSource = 'managed' | 'external' | 'none';

export type ResolveServerPathConfig = {
  externalPath: string;
  managedEnabled: boolean;
};

export type ResolveServerPathDeps = {
  externalPathExists: (path: string) => boolean;
  installManaged: () => Promise<string>;
};

export type ResolveServerPathResult = {
  source: ServerPathSource;
  path: string;
  managedError?: unknown;
  // Set when thrift.server.path is configured but no file exists there.
  missingExternalPath?: string;
};

// thrift.server.path is an override: when it names an existing file, that
// binary runs and managed install is not attempted. A configured path that
// does not exist falls through to managed install (when enabled) and is
// reported in missingExternalPath so the caller can warn about it.
export async function resolveServerPath(
  config: ResolveServerPathConfig,
  deps: ResolveServerPathDeps,
): Promise<ResolveServerPathResult> {
  const externalPath = config.externalPath.trim();
  let missingExternalPath: string | undefined;
  if (externalPath !== '') {
    if (deps.externalPathExists(externalPath)) {
      return { source: 'external', path: externalPath };
    }
    missingExternalPath = externalPath;
  }

  if (!config.managedEnabled) {
    return { source: 'none', path: '', missingExternalPath };
  }

  try {
    const managedPath = (await deps.installManaged()).trim();
    if (managedPath === '') {
      throw new Error('managed install returned empty path');
    }
    return { source: 'managed', path: managedPath, missingExternalPath };
  } catch (err) {
    return { source: 'none', path: '', managedError: err, missingExternalPath };
  }
}

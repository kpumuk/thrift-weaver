import * as crypto from 'node:crypto';
import type { BigIntStats } from 'node:fs';
import * as fs from 'node:fs/promises';
import * as os from 'node:os';
import * as path from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';

import AdmZip = require('adm-zip');
import * as tar from 'tar';

export type ManagedInstallPlatform = {
  os: string;
  arch: string;
};

export type ManagedInstallConfig = {
  manifestURL: string;
  storageDir: string;
  platform?: ManagedInstallPlatform;
  allowInsecureHTTP?: boolean;
  failAfterBackupForTest?: boolean;
};

export type ManagedInstallDeps = {
  fetchBytes?: (url: string) => Promise<Uint8Array>;
  log?: (message: string) => void;
  warn?: (message: string) => void;
  // Shows a message to the user. Called only when a downloaded archive fails
  // its checksum and the installed binary is kept; every other failed update
  // goes to warn alone.
  notify?: (message: string) => void;
  // Milliseconds since the epoch; tests replace it to move past the daily check.
  now?: () => number;
};

// Thrown when a downloaded archive does not match its manifest checksum.
export class ManagedInstallChecksumError extends Error {
  constructor(readonly filename: string) {
    super(`managed install checksum mismatch for ${filename}`);
  }
}

type RawManifest = {
  schema_version: number;
  tool: string;
  version: string;
  platforms: RawPlatformItem[];
};

type RawPlatformItem = {
  os: string;
  arch: string;
  url: string;
  sha256: string;
  size_bytes: number;
  filename: string;
};

export type Manifest = {
  schemaVersion: number;
  tool: string;
  version: string;
  platforms: ManifestPlatformItem[];
};

export type ManifestPlatformItem = {
  os: string;
  arch: string;
  url: string;
  sha256: string;
  sizeBytes: number;
  filename: string;
};

const managedRootDir = 'managed-thriftls';
const installMetadataFile = 'install.json';
const lastCheckFile = 'last-check.json';
const updateCheckIntervalMs = 24 * 60 * 60 * 1000;
const installLockDir = 'install.lock';
const staleInstallLockMs = 30_000;
const installLockRetryMs = 20;

// Recorded next to the current binary so a restart can tell whether the
// manifest still points at the archive that produced it.
type InstallMetadata = {
  version: string;
  os: string;
  arch: string;
  sha256: string;
};

// Recorded in the managed root, which every window shares, when a check
// reaches a verdict on the manifest at manifestURL, so the windows share one
// check a day.
type LastCheck = {
  manifestURL: string;
  checkedAt: string;
};

export function parseManifestJSON(jsonText: string): Manifest {
  let parsed: unknown;
  try {
    parsed = JSON.parse(jsonText);
  } catch (err) {
    throw new Error(`invalid managed-install manifest JSON: ${String(err)}`);
  }

  const manifest = parsed as Partial<RawManifest>;
  if (manifest.schema_version !== 1) {
    throw new Error(`unsupported manifest schema_version: ${String(manifest.schema_version)}`);
  }
  if (manifest.tool !== 'thriftls') {
    throw new Error(`unsupported manifest tool: ${String(manifest.tool)}`);
  }
  if (typeof manifest.version !== 'string' || manifest.version.trim() === '') {
    throw new Error('manifest version is required');
  }
  if (!Array.isArray(manifest.platforms) || manifest.platforms.length === 0) {
    throw new Error('manifest platforms must be a non-empty array');
  }

  const platforms = manifest.platforms.map(validatePlatformItem);
  return {
    schemaVersion: manifest.schema_version,
    tool: manifest.tool,
    version: manifest.version,
    platforms,
  };
}

function validatePlatformItem(item: unknown): ManifestPlatformItem {
  const raw = item as Partial<RawPlatformItem>;
  if (typeof raw.os !== 'string' || raw.os.trim() === '') {
    throw new Error('manifest platform item is missing os');
  }
  if (typeof raw.arch !== 'string' || raw.arch.trim() === '') {
    throw new Error('manifest platform item is missing arch');
  }
  if (typeof raw.url !== 'string' || raw.url.trim() === '') {
    throw new Error('manifest platform item is missing url');
  }
  if (typeof raw.filename !== 'string' || raw.filename.trim() === '') {
    throw new Error('manifest platform item is missing filename');
  }
  if (typeof raw.sha256 !== 'string' || !/^[a-fA-F0-9]{64}$/.test(raw.sha256)) {
    throw new Error('manifest platform item has invalid sha256');
  }
  if (typeof raw.size_bytes !== 'number' || !Number.isFinite(raw.size_bytes) || raw.size_bytes <= 0) {
    throw new Error('manifest platform item has invalid size_bytes');
  }

  return {
    os: raw.os,
    arch: raw.arch,
    url: raw.url,
    sha256: raw.sha256.toLowerCase(),
    sizeBytes: Math.trunc(raw.size_bytes),
    filename: raw.filename,
  };
}

export function currentPlatform(): ManagedInstallPlatform {
  return {
    os: mapNodeOS(process.platform),
    arch: mapNodeArch(process.arch),
  };
}

function mapNodeOS(platform: NodeJS.Platform): string {
  switch (platform) {
    case 'linux':
      return 'linux';
    case 'darwin':
      return 'darwin';
    case 'win32':
      return 'windows';
    default:
      return platform;
  }
}

function mapNodeArch(arch: string): string {
  switch (arch) {
    case 'x64':
      return 'amd64';
    case 'arm64':
      return 'arm64';
    default:
      return arch;
  }
}

export function selectPlatformArtifact(manifest: Manifest, platform: ManagedInstallPlatform): ManifestPlatformItem {
  const candidates = manifest.platforms
    .filter((p) => p.os === platform.os && p.arch === platform.arch)
    .sort((a, b) => {
      if (a.filename !== b.filename) {
        return a.filename.localeCompare(b.filename);
      }
      return a.url.localeCompare(b.url);
    });

  if (candidates.length === 0) {
    throw new Error(`no managed-install artifact for platform ${platform.os}/${platform.arch}`);
  }
  return candidates[0];
}

export async function installManagedThriftls(
  config: ManagedInstallConfig,
  deps: ManagedInstallDeps = {},
): Promise<string> {
  const log = deps.log ?? (() => undefined);
  const warn = deps.warn ?? log;
  const allowInsecureHTTP = config.allowInsecureHTTP === true;
  const fetchBytes = deps.fetchBytes ?? ((url: string) => fetchBytesDefault(url, allowInsecureHTTP));

  if (config.manifestURL.trim() === '') {
    throw new Error('managed install manifest URL is empty');
  }

  const platform = config.platform ?? currentPlatform();
  const managedRoot = path.join(config.storageDir, managedRootDir);
  const binaryName = platform.os === 'windows' ? 'thriftls.exe' : 'thriftls';
  const currentDir = path.join(managedRoot, 'current');
  const currentBinary = path.join(currentDir, binaryName);
  const now = deps.now ?? Date.now;
  const recordCheck = async (): Promise<void> => {
    try {
      await writeLastCheck(managedRoot, { manifestURL: config.manifestURL, checkedAt: new Date(now()).toISOString() });
    } catch (err) {
      warn(`managed-install: could not record the update check: ${err instanceof Error ? err.message : String(err)}`);
    }
  };

  try {
    await restoreInterruptedUpdate(managedRoot);
    const installed = await pathExists(currentBinary);
    const lastCheck = installed ? await readLastCheck(managedRoot) : undefined;
    const checkReason = installed ? updateCheckReason(lastCheck, config.manifestURL, now()) : 'no managed thriftls is installed';
    if (checkReason === undefined) {
      log(
        `managed-install: skipped the update check: the last one was at ${lastCheck?.checkedAt}, less than 24 hours ago; using installed ${currentBinary}`,
      );
      return currentBinary;
    }
    log(`managed-install: checking ${config.manifestURL} for thriftls: ${checkReason}`);

    const manifestRaw = await fetchBytes(config.manifestURL);
    const manifest = parseManifestJSON(bytesToUTF8(manifestRaw));
    const artifact = selectPlatformArtifact(manifest, platform);
    const wanted: InstallMetadata = {
      version: manifest.version,
      os: platform.os,
      arch: platform.arch,
      sha256: artifact.sha256,
    };

    if (installed && sameInstall(await readInstallMetadata(currentDir), wanted)) {
      log(`managed-install: thriftls ${manifest.version} is already installed`);
      await recordCheck();
      return currentBinary;
    }

    log(`managed-install: selected ${artifact.filename} for ${platform.os}/${platform.arch}`);
    await downloadAndInstall(fetchBytes, artifact, wanted, managedRoot, binaryName, config.failAfterBackupForTest === true);
    await recordCheck();
    return currentBinary;
  } catch (err) {
    // A rejected archive counts as a check, so the same archive is not
    // downloaded and reported again until the next daily check.
    const mismatch = err instanceof ManagedInstallChecksumError;
    if (mismatch) {
      await recordCheck();
    }
    // A failed check or update must not take away a working server: fall back
    // to the last-known-good binary when there is one.
    if (!(await pathExists(currentBinary))) {
      throw err;
    }
    warn(`managed-install: update failed (${err instanceof Error ? err.message : String(err)}); using installed ${currentBinary}`);
    if (mismatch) {
      const installedVersion = (await readInstallMetadata(currentDir))?.version;
      deps.notify?.(
        `The downloaded thriftls archive ${err.filename} does not match its manifest checksum and was not installed. Keeping the installed thriftls${
          typeof installedVersion === 'string' ? ` ${installedVersion}` : ''
        }.`,
      );
    }
    return currentBinary;
  }
}

// Returns why the manifest must be fetched, or undefined when the last check
// of this manifest URL is less than updateCheckIntervalMs old.
function updateCheckReason(last: LastCheck | undefined, manifestURL: string, now: number): string | undefined {
  if (last === undefined) {
    return 'no earlier update check is recorded';
  }
  if (last.manifestURL !== manifestURL) {
    return 'thrift.managedInstall.manifestUrl changed since the last check';
  }
  const checkedAt = Date.parse(last.checkedAt);
  if (!Number.isFinite(checkedAt) || checkedAt > now) {
    return `the recorded last check time (${last.checkedAt}) is not in the past`;
  }
  if (now - checkedAt >= updateCheckIntervalMs) {
    return `the last check was at ${last.checkedAt}, more than 24 hours ago`;
  }
  return undefined;
}

async function readLastCheck(managedRoot: string): Promise<LastCheck | undefined> {
  try {
    const parsed = JSON.parse(await fs.readFile(path.join(managedRoot, lastCheckFile), 'utf8')) as Partial<LastCheck> | null;
    if (typeof parsed?.manifestURL === 'string' && typeof parsed.checkedAt === 'string') {
      return { manifestURL: parsed.manifestURL, checkedAt: parsed.checkedAt };
    }
  } catch {
    // A missing or torn record only means the next start checks again.
  }
  return undefined;
}

// Written to a unique file and renamed into place, so a window reading the
// record never sees one half written by another window.
async function writeLastCheck(managedRoot: string, record: LastCheck): Promise<void> {
  await fs.mkdir(managedRoot, { recursive: true });
  const target = path.join(managedRoot, lastCheckFile);
  const temp = `${target}.${crypto.randomUUID()}.tmp`;
  try {
    await fs.writeFile(temp, `${JSON.stringify(record)}\n`);
    await fs.rename(temp, target);
  } finally {
    await fs.rm(temp, { force: true });
  }
}

async function downloadAndInstall(
  fetchBytes: (url: string) => Promise<Uint8Array>,
  artifact: ManifestPlatformItem,
  metadata: InstallMetadata,
  managedRoot: string,
  binaryName: string,
  failAfterBackupForTest: boolean,
): Promise<void> {
  const archiveBytes = await fetchBytes(artifact.url);
  if (archiveBytes.byteLength !== artifact.sizeBytes) {
    throw new Error(
      `managed install artifact size mismatch: got ${archiveBytes.byteLength}, expected ${artifact.sizeBytes}`,
    );
  }

  const actualSHA = sha256Hex(archiveBytes);
  if (actualSHA !== artifact.sha256) {
    throw new ManagedInstallChecksumError(artifact.filename);
  }

  const tempRoot = await fs.mkdtemp(path.join(os.tmpdir(), 'thrift-weaver-install-'));
  const archivePath = path.join(tempRoot, artifact.filename);
  const extractDir = path.join(tempRoot, 'extract');
  await fs.mkdir(extractDir, { recursive: true });
  await fs.writeFile(archivePath, archiveBytes);

  try {
    await extractArchiveSafe(archivePath, extractDir);
    const extractedBinary = await findBinary(extractDir, binaryName);
    if (extractedBinary === '') {
      throw new Error(`managed install archive does not contain ${binaryName}`);
    }

    const currentDir = path.join(managedRoot, 'current');
    const currentBinary = path.join(currentDir, binaryName);
    const backupDir = path.join(managedRoot, 'backup');
    await fs.mkdir(managedRoot, { recursive: true });
    // Unique per call: two windows that install in the same millisecond must
    // not stage into one directory.
    const stagingDir = await fs.mkdtemp(path.join(managedRoot, 'staging-'));
    try {
      const stagingBinary = path.join(stagingDir, binaryName);
      await fs.copyFile(extractedBinary, stagingBinary);
      if (metadata.os !== 'windows') {
        await fs.chmod(stagingBinary, 0o755);
      }
      await fs.writeFile(path.join(stagingDir, installMetadataFile), `${JSON.stringify(metadata)}\n`);

      await withInstallLock(managedRoot, async () => {
        // Another window may have installed this release while we downloaded it.
        if ((await pathExists(currentBinary)) && sameInstall(await readInstallMetadata(currentDir), metadata)) {
          return;
        }

        if (!(await pathExists(currentDir)) && (await pathExists(backupDir))) {
          // A window died mid-swap after this call started: keep its backup
          // as the last-known-good install instead of deleting it.
          await fs.rename(backupDir, currentDir);
        }
        await removeDirIfExists(backupDir);
        const hadCurrent = await pathExists(currentDir);
        if (hadCurrent) {
          await fs.rename(currentDir, backupDir);
        }
        try {
          if (failAfterBackupForTest) {
            throw new Error('managed install simulated failure after backup');
          }
          await fs.rename(stagingDir, currentDir);
        } catch (err) {
          // The lock keeps other windows out, so a failed rename left no
          // current/ behind: only the previous install needs to go back.
          if (hadCurrent) {
            await fs.rename(backupDir, currentDir);
          }
          throw err;
        }
        await removeDirIfExists(backupDir);

        if (!(await pathExists(currentBinary))) {
          throw new Error('managed install completed without current binary');
        }
        // Older releases kept a never-read copy of every installed version here.
        await removeDirIfExists(path.join(managedRoot, 'versions'));
      });
    } finally {
      await removeDirIfExists(stagingDir);
    }
  } finally {
    await removeDirIfExists(tempRoot);
  }
}

// Every VS Code window runs its own extension host against the same storage,
// so the swap of current/ is serialized across processes by an exclusive
// mkdir, which is atomic on every platform. The swap takes milliseconds; a
// lock older than staleInstallLockMs was left by a window that died holding
// it and is taken over.
async function withInstallLock(managedRoot: string, fn: () => Promise<void>): Promise<void> {
  const lockDir = path.join(managedRoot, installLockDir);
  for (;;) {
    try {
      await fs.mkdir(lockDir);
      break;
    } catch (err) {
      if ((err as NodeJS.ErrnoException).code !== 'EEXIST') {
        throw err;
      }
    }
    await removeStaleInstallLock(lockDir);
    await sleep(installLockRetryMs);
  }
  try {
    await fn();
  } finally {
    await removeDirIfExists(lockDir);
  }
}

async function removeStaleInstallLock(lockDir: string): Promise<void> {
  let stale: BigIntStats;
  try {
    stale = await fs.stat(lockDir, { bigint: true });
  } catch {
    return;
  }
  if (Date.now() - Number(stale.mtimeMs) < staleInstallLockMs) {
    return;
  }
  // Move the lock aside instead of deleting it, so that of two windows taking
  // over the same stale lock, the slower one cannot delete the fresh lock the
  // faster one has just made.
  const taken = `${lockDir}.stale-${crypto.randomUUID()}`;
  try {
    await fs.rename(lockDir, taken);
  } catch {
    return;
  }
  if ((await fs.stat(taken, { bigint: true })).ino !== stale.ino) {
    await fs.rename(taken, lockDir).catch(() => removeDirIfExists(taken));
    return;
  }
  await removeDirIfExists(taken);
}

// A window that dies between moving current/ to backup/ and moving the new
// release into current/ leaves only backup/. Put it back, so that the next
// start reuses or falls back to it instead of starting with no binary.
async function restoreInterruptedUpdate(managedRoot: string): Promise<void> {
  const currentDir = path.join(managedRoot, 'current');
  const backupDir = path.join(managedRoot, 'backup');
  if ((await pathExists(currentDir)) || !(await pathExists(backupDir))) {
    return;
  }
  await withInstallLock(managedRoot, async () => {
    // Recheck under the lock: another window may have restored or updated it.
    if (!(await pathExists(currentDir)) && (await pathExists(backupDir))) {
      await fs.rename(backupDir, currentDir);
    }
  });
}

async function readInstallMetadata(dir: string): Promise<Partial<InstallMetadata> | null | undefined> {
  try {
    return JSON.parse(await fs.readFile(path.join(dir, installMetadataFile), 'utf8')) as Partial<InstallMetadata> | null;
  } catch {
    return undefined;
  }
}

function sameInstall(installed: Partial<InstallMetadata> | null | undefined, wanted: InstallMetadata): boolean {
  return (
    installed?.version === wanted.version &&
    installed.os === wanted.os &&
    installed.arch === wanted.arch &&
    installed.sha256 === wanted.sha256
  );
}

async function fetchBytesDefault(urlString: string, allowInsecureHTTP: boolean): Promise<Uint8Array> {
  const url = new URL(urlString);
  if (!allowInsecureHTTP && url.protocol !== 'https:') {
    throw new Error(`managed install refuses non-HTTPS URL: ${urlString}`);
  }

  const response = await fetch(url);
  if (!response.ok) {
    throw new Error(`managed install HTTP ${response.status} for ${urlString}`);
  }

  const buffer = new Uint8Array(await response.arrayBuffer());
  if (buffer.byteLength === 0) {
    throw new Error(`managed install download is empty: ${urlString}`);
  }
  return buffer;
}

function bytesToUTF8(data: Uint8Array): string {
  return Buffer.from(data).toString('utf8');
}

function sha256Hex(data: Uint8Array): string {
  return crypto.createHash('sha256').update(data).digest('hex').toLowerCase();
}

async function extractArchiveSafe(archivePath: string, extractDir: string): Promise<void> {
  if (archivePath.endsWith('.zip')) {
    await extractZipSafe(archivePath, extractDir);
    return;
  }
  if (archivePath.endsWith('.tar.gz')) {
    await extractTarGzSafe(archivePath, extractDir);
    return;
  }
  throw new Error(`unsupported managed install archive format: ${path.basename(archivePath)}`);
}

async function extractZipSafe(archivePath: string, extractDir: string): Promise<void> {
  const zip = new AdmZip(archivePath);
  const entries = zip.getEntries();
  for (const entry of entries) {
    assertSafeArchiveEntryPath(entry.entryName);
  }
  zip.extractAllTo(extractDir, true);
}

async function extractTarGzSafe(archivePath: string, extractDir: string): Promise<void> {
  await tar.t({
    file: archivePath,
    gzip: true,
    onReadEntry(entry: { path: string }): void {
      assertSafeArchiveEntryPath(entry.path);
    },
  });

  await tar.x({
    file: archivePath,
    cwd: extractDir,
    gzip: true,
    strict: true,
  });
}

export function assertSafeArchiveEntryPath(entryPath: string): void {
  const unix = entryPath.replaceAll('\\', '/');
  const normalized = path.posix.normalize(unix);
  if (normalized === '' || normalized === '.' || normalized.startsWith('/')) {
    throw new Error(`unsafe archive entry path: ${entryPath}`);
  }
  if (normalized === '..' || normalized.startsWith('../') || normalized.includes('/../')) {
    throw new Error(`unsafe archive entry path: ${entryPath}`);
  }
  if (/^[A-Za-z]:/.test(normalized)) {
    throw new Error(`unsafe archive entry path: ${entryPath}`);
  }
}

async function findBinary(root: string, binaryName: string): Promise<string> {
  const matches: string[] = [];

  async function walk(dir: string): Promise<void> {
    const entries = await fs.readdir(dir, { withFileTypes: true });
    for (const entry of entries) {
      const full = path.join(dir, entry.name);
      if (entry.isDirectory()) {
        await walk(full);
        continue;
      }
      if (entry.isFile() && entry.name === binaryName) {
        matches.push(full);
      }
    }
  }

  await walk(root);
  matches.sort((a, b) => {
    const depthA = a.split(path.sep).length;
    const depthB = b.split(path.sep).length;
    if (depthA !== depthB) {
      return depthA - depthB;
    }
    return a.localeCompare(b);
  });
  return matches[0] ?? '';
}

async function pathExists(targetPath: string): Promise<boolean> {
  try {
    await fs.stat(targetPath);
    return true;
  } catch {
    return false;
  }
}

async function removeDirIfExists(dirPath: string): Promise<void> {
  await fs.rm(dirPath, { recursive: true, force: true });
}

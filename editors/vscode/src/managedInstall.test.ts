import * as assert from 'node:assert/strict';
import * as crypto from 'node:crypto';
import * as fs from 'node:fs/promises';
import * as os from 'node:os';
import * as path from 'node:path';
import * as zlib from 'node:zlib';
import { test } from 'node:test';

import * as tar from 'tar';

import {
  assertSafeArchiveEntryPath,
  installManagedThriftls,
  parseManifestJSON,
  selectPlatformArtifact,
  type Manifest,
} from './managedInstall';

function sha256Hex(data: Uint8Array): string {
  return crypto.createHash('sha256').update(data).digest('hex');
}

function manifestJSON(version: string, platform: { os: string; arch: string; url: string; sha: string; size: number; filename: string }): string {
  return JSON.stringify({
    schema_version: 1,
    tool: 'thriftls',
    version,
    platforms: [
      {
        os: platform.os,
        arch: platform.arch,
        url: platform.url,
        sha256: platform.sha,
        size_bytes: platform.size,
        filename: platform.filename,
      },
    ],
  });
}

async function createTarGzBinaryArchive(binaryName: string, binaryContents: string): Promise<Uint8Array> {
  const root = await fs.mkdtemp(path.join(os.tmpdir(), 'thrift-weaver-test-tar-'));
  const payloadDir = path.join(root, 'payload');
  const outPath = path.join(root, 'archive.tar.gz');
  try {
    await fs.mkdir(path.join(payloadDir, 'bin'), { recursive: true });
    const fullBinPath = path.join(payloadDir, 'bin', binaryName);
    await fs.writeFile(fullBinPath, binaryContents, { mode: 0o755 });

    await tar.c({ gzip: true, cwd: payloadDir, file: outPath }, ['bin']);
    return await fs.readFile(outPath);
  } finally {
    await fs.rm(root, { recursive: true, force: true });
  }
}

test('parseManifestJSON validates schema and maps fields', () => {
  const parsed = parseManifestJSON(
    JSON.stringify({
      schema_version: 1,
      tool: 'thriftls',
      version: '1.2.3',
      platforms: [
        {
          os: 'linux',
          arch: 'amd64',
          url: 'https://example.invalid/thriftls.tar.gz',
          sha256: 'a'.repeat(64),
          size_bytes: 123,
          filename: 'thriftls_1.2.3_linux_amd64.tar.gz',
        },
      ],
    }),
  );

  assert.equal(parsed.schemaVersion, 1);
  assert.equal(parsed.version, '1.2.3');
  assert.equal(parsed.platforms[0].sizeBytes, 123);
});

test('selectPlatformArtifact is deterministic for duplicate matches', () => {
  const manifest: Manifest = {
    schemaVersion: 1,
    tool: 'thriftls',
    version: '1.0.0',
    platforms: [
      {
        os: 'linux',
        arch: 'amd64',
        url: 'https://example.invalid/b.tar.gz',
        sha256: 'b'.repeat(64),
        sizeBytes: 11,
        filename: 'b.tar.gz',
      },
      {
        os: 'linux',
        arch: 'amd64',
        url: 'https://example.invalid/a.tar.gz',
        sha256: 'a'.repeat(64),
        sizeBytes: 10,
        filename: 'a.tar.gz',
      },
    ],
  };

  const selected = selectPlatformArtifact(manifest, { os: 'linux', arch: 'amd64' });
  assert.equal(selected.filename, 'a.tar.gz');
});

test('installManagedThriftls installs and returns current binary', async () => {
  const storageDir = await fs.mkdtemp(path.join(os.tmpdir(), 'thrift-weaver-test-install-'));
  const archive = await createTarGzBinaryArchive('thriftls', '#!/bin/sh\necho ok\n');
  const archiveSHA = sha256Hex(archive);

  const manifestURL = 'https://example.invalid/manifest.json';
  const archiveURL = 'https://example.invalid/thriftls_1.0.0_linux_amd64.tar.gz';
  const manifest = manifestJSON('1.0.0', {
    os: 'linux',
    arch: 'amd64',
    url: archiveURL,
    sha: archiveSHA,
    size: archive.byteLength,
    filename: 'thriftls_1.0.0_linux_amd64.tar.gz',
  });

  const data = new Map<string, Uint8Array>([
    [manifestURL, Buffer.from(manifest, 'utf8')],
    [archiveURL, archive],
  ]);
  const fetchFromMap = async (url: string): Promise<Uint8Array> => {
    const value = data.get(url);
    assert.ok(value, `unexpected URL ${url}`);
    return value;
  };

  try {
    const installed = await installManagedThriftls(
      {
        manifestURL,
        storageDir,
        platform: { os: 'linux', arch: 'amd64' },
      },
      {
        fetchBytes: fetchFromMap,
      },
    );

    const content = await fs.readFile(installed, 'utf8');
    assert.match(content, /echo ok/);
  } finally {
    await fs.rm(storageDir, { recursive: true, force: true });
  }
});

test('installManagedThriftls refuses checksum mismatch', async () => {
  const storageDir = await fs.mkdtemp(path.join(os.tmpdir(), 'thrift-weaver-test-install-mismatch-'));
  const archive = await createTarGzBinaryArchive('thriftls', '#!/bin/sh\necho mismatch\n');

  const manifestURL = 'https://example.invalid/manifest.json';
  const archiveURL = 'https://example.invalid/thriftls_1.0.0_linux_amd64.tar.gz';
  const manifest = manifestJSON('1.0.0', {
    os: 'linux',
    arch: 'amd64',
    url: archiveURL,
    sha: '0'.repeat(64),
    size: archive.byteLength,
    filename: 'thriftls_1.0.0_linux_amd64.tar.gz',
  });

  const data = new Map<string, Uint8Array>([
    [manifestURL, Buffer.from(manifest, 'utf8')],
    [archiveURL, archive],
  ]);
  const fetchFromMap = async (url: string): Promise<Uint8Array> => {
    const value = data.get(url);
    assert.ok(value, `unexpected URL ${url}`);
    return value;
  };

  try {
    await assert.rejects(
      installManagedThriftls(
        {
          manifestURL,
          storageDir,
          platform: { os: 'linux', arch: 'amd64' },
        },
        {
          fetchBytes: fetchFromMap,
        },
      ),
      /checksum mismatch/,
    );
  } finally {
    await fs.rm(storageDir, { recursive: true, force: true });
  }
});

test('installManagedThriftls rolls back to last-known-good on failed update', async () => {
  const storageDir = await fs.mkdtemp(path.join(os.tmpdir(), 'thrift-weaver-test-install-rollback-'));
  const archive = await createTarGzBinaryArchive('thriftls', '#!/bin/sh\necho new\n');
  const archiveSHA = sha256Hex(archive);

  const currentDir = path.join(storageDir, 'managed-thriftls', 'current');
  const currentBin = path.join(currentDir, 'thriftls');
  await fs.mkdir(currentDir, { recursive: true });
  await fs.writeFile(currentBin, '#!/bin/sh\necho old\n', { mode: 0o755 });

  const manifestURL = 'https://example.invalid/manifest.json';
  const archiveURL = 'https://example.invalid/thriftls_1.0.1_linux_amd64.tar.gz';
  const manifest = manifestJSON('1.0.1', {
    os: 'linux',
    arch: 'amd64',
    url: archiveURL,
    sha: archiveSHA,
    size: archive.byteLength,
    filename: 'thriftls_1.0.1_linux_amd64.tar.gz',
  });

  const data = new Map<string, Uint8Array>([
    [manifestURL, Buffer.from(manifest, 'utf8')],
    [archiveURL, archive],
  ]);
  const fetchFromMap = async (url: string): Promise<Uint8Array> => {
    const value = data.get(url);
    assert.ok(value, `unexpected URL ${url}`);
    return value;
  };
  const warnings: string[] = [];

  try {
    const installed = await installManagedThriftls(
      {
        manifestURL,
        storageDir,
        platform: { os: 'linux', arch: 'amd64' },
        failAfterBackupForTest: true,
      },
      {
        fetchBytes: fetchFromMap,
        warn: (message) => warnings.push(message),
      },
    );

    assert.equal(installed, currentBin);
    const content = await fs.readFile(currentBin, 'utf8');
    assert.match(content, /echo old/);
    assert.equal(warnings.length, 1);
    assert.match(warnings[0], /simulated failure/);
  } finally {
    await fs.rm(storageDir, { recursive: true, force: true });
  }
});

type Release = {
  version: string;
  binaryContents: string;
  // Overrides the manifest checksum to simulate a tampered or corrupt archive.
  manifestSHA?: string;
};

// Serves one release at a time from a fake manifest endpoint and records
// every URL fetched, so tests can tell a manifest check from a download.
async function fakeReleaseServer(initial: Release) {
  const manifestURL = 'https://example.invalid/manifest.json';
  const fetched: string[] = [];
  let offline = false;
  let data = new Map<string, Uint8Array>();

  async function publish(release: Release): Promise<void> {
    const archive = await createTarGzBinaryArchive('thriftls', release.binaryContents);
    const filename = `thriftls_${release.version}_linux_amd64.tar.gz`;
    const archiveURL = `https://example.invalid/${filename}`;
    const manifest = manifestJSON(release.version, {
      os: 'linux',
      arch: 'amd64',
      url: archiveURL,
      sha: release.manifestSHA ?? sha256Hex(archive),
      size: archive.byteLength,
      filename,
    });
    data = new Map([
      [manifestURL, Buffer.from(manifest, 'utf8')],
      [archiveURL, archive],
    ]);
  }
  await publish(initial);

  return {
    manifestURL,
    fetched,
    publish,
    setOffline(value: boolean): void {
      offline = value;
    },
    async fetchBytes(url: string): Promise<Uint8Array> {
      fetched.push(url);
      if (offline) {
        throw new Error('getaddrinfo ENOTFOUND example.invalid');
      }
      const value = data.get(url);
      assert.ok(value, `unexpected URL ${url}`);
      return value;
    },
  };
}

const hourMs = 60 * 60 * 1000;

// A clock the tests move by hand, so the daily update check needs no sleeping.
function fakeClock() {
  let now = Date.parse('2026-11-29T12:00:00Z');
  return {
    now: () => now,
    advance(ms: number): void {
      now += ms;
    },
  };
}

async function withStorage(fn: (storageDir: string) => Promise<void>): Promise<void> {
  const storageDir = await fs.mkdtemp(path.join(os.tmpdir(), 'thrift-weaver-test-install-reuse-'));
  try {
    await fn(storageDir);
  } finally {
    await fs.rm(storageDir, { recursive: true, force: true });
  }
}

// Installs with an injected clock and records every warning and notification,
// as the extension would see them.
function installer(server: Awaited<ReturnType<typeof fakeReleaseServer>>, storageDir: string, clock = fakeClock()) {
  const warnings: string[] = [];
  const notifications: string[] = [];
  const logs: string[] = [];
  const install = () =>
    installManagedThriftls(
      { manifestURL: server.manifestURL, storageDir, platform: { os: 'linux', arch: 'amd64' } },
      {
        fetchBytes: (url) => server.fetchBytes(url),
        log: (message) => logs.push(message),
        warn: (message) => warnings.push(message),
        notify: (message) => notifications.push(message),
        now: clock.now,
      },
    );
  return { install, clock, warnings, notifications, logs };
}

test('installManagedThriftls reuses the installed version and downloads only a new one', async () => {
  await withStorage(async (storageDir) => {
    const server = await fakeReleaseServer({ version: '1.0.0', binaryContents: '#!/bin/sh\necho v1\n' });
    const { install, clock } = installer(server, storageDir);

    const first = await install();
    assert.equal(server.fetched.length, 2);

    clock.advance(25 * hourMs);
    server.fetched.length = 0;
    const second = await install();
    assert.equal(second, first);
    assert.deepEqual(server.fetched, [server.manifestURL]);

    clock.advance(25 * hourMs);
    server.fetched.length = 0;
    await server.publish({ version: '1.0.1', binaryContents: '#!/bin/sh\necho v2\n' });
    const third = await install();
    assert.equal(third, first);
    assert.equal(server.fetched.length, 2);
    assert.match(await fs.readFile(third, 'utf8'), /echo v2/);

    const managedEntries = await fs.readdir(path.join(storageDir, 'managed-thriftls'));
    assert.deepEqual(managedEntries.sort(), ['current', 'last-check.json']);
  });
});

test('installManagedThriftls checks for an update at most once a day while a binary is installed', async () => {
  await withStorage(async (storageDir) => {
    const server = await fakeReleaseServer({ version: '1.0.0', binaryContents: '#!/bin/sh\necho v1\n' });
    const { install, clock, logs } = installer(server, storageDir);
    const installed = await install();

    // A release published within the 24 hours is not seen, and no request is made.
    await server.publish({ version: '1.0.1', binaryContents: '#!/bin/sh\necho v2\n' });
    server.fetched.length = 0;
    logs.length = 0;
    clock.advance(23 * hourMs);
    assert.equal(await install(), installed);
    assert.deepEqual(server.fetched, []);
    assert.match(await fs.readFile(installed, 'utf8'), /echo v1/);
    assert.equal(logs.length, 1);
    assert.match(logs[0], /skipped the update check: the last one was at 2026-11-29T12:00:00.000Z, less than 24 hours ago/);

    // Just past 24 hours after the last successful check, the next start checks and updates.
    logs.length = 0;
    clock.advance(hourMs);
    assert.equal(await install(), installed);
    assert.equal(server.fetched.length, 2);
    assert.match(await fs.readFile(installed, 'utf8'), /echo v2/);
    assert.match(logs[0], /checking .* for thriftls: the last check was at 2026-11-29T12:00:00.000Z, more than 24 hours ago/);

    // That check starts a new 24 hours.
    server.fetched.length = 0;
    clock.advance(hourMs);
    await install();
    assert.deepEqual(server.fetched, []);
  });
});

test('installManagedThriftls always checks when no binary is installed', async () => {
  await withStorage(async (storageDir) => {
    const server = await fakeReleaseServer({ version: '1.0.0', binaryContents: '#!/bin/sh\necho v1\n' });
    const { install, logs } = installer(server, storageDir);
    const installed = await install();

    // A fresh check is recorded, but the binary is gone: install again at once.
    await fs.rm(path.join(storageDir, 'managed-thriftls', 'current'), { recursive: true });
    server.fetched.length = 0;
    logs.length = 0;
    assert.equal(await install(), installed);
    assert.equal(server.fetched.length, 2);
    assert.match(logs[0], /checking .* for thriftls: no managed thriftls is installed/);
    assert.match(await fs.readFile(installed, 'utf8'), /echo v1/);
  });
});

test('installManagedThriftls checks at once when the manifest URL changes', async () => {
  await withStorage(async (storageDir) => {
    const server = await fakeReleaseServer({ version: '1.0.0', binaryContents: '#!/bin/sh\necho v1\n' });
    const clock = fakeClock();
    await installer(server, storageDir, clock).install();
    const managedRoot = path.join(storageDir, 'managed-thriftls');
    const record = JSON.parse(await fs.readFile(path.join(managedRoot, 'last-check.json'), 'utf8'));
    record.manifestURL = 'https://mirror.example.invalid/manifest.json';
    await fs.writeFile(path.join(managedRoot, 'last-check.json'), JSON.stringify(record));

    const { install, logs } = installer(server, storageDir, clock);
    server.fetched.length = 0;
    await install();
    assert.deepEqual(server.fetched, [server.manifestURL]);
    assert.match(logs[0], /manifestUrl changed since the last check/);
  });
});

test('installManagedThriftls falls back to the installed binary when the update cannot be fetched', async () => {
  await withStorage(async (storageDir) => {
    const server = await fakeReleaseServer({ version: '1.0.0', binaryContents: '#!/bin/sh\necho v1\n' });
    const { install, clock, warnings, notifications } = installer(server, storageDir);

    server.setOffline(true);
    await assert.rejects(install(), /ENOTFOUND/);
    assert.deepEqual(warnings, []);

    server.setOffline(false);
    const installed = await install();

    clock.advance(25 * hourMs);
    server.setOffline(true);
    assert.equal(await install(), installed);
    assert.match(await fs.readFile(installed, 'utf8'), /echo v1/);
    assert.equal(warnings.length, 1);
    assert.match(warnings[0], /ENOTFOUND/);
    // A network failure stays in the log.
    assert.deepEqual(notifications, []);

    // It does not start the 24 hours: the next start tries again.
    server.fetched.length = 0;
    server.setOffline(false);
    clock.advance(hourMs);
    await install();
    assert.deepEqual(server.fetched, [server.manifestURL]);
  });
});

test('installManagedThriftls logs other failed updates without a notification', async () => {
  await withStorage(async (storageDir) => {
    const server = await fakeReleaseServer({ version: '1.0.0', binaryContents: '#!/bin/sh\necho v1\n' });
    const { install, clock, warnings, notifications } = installer(server, storageDir);
    const installed = await install();

    // A bad manifest.
    clock.advance(25 * hourMs);
    const fetchBroken = installManagedThriftls(
      { manifestURL: server.manifestURL, storageDir, platform: { os: 'linux', arch: 'amd64' } },
      {
        fetchBytes: async () => Buffer.from('{not json', 'utf8'),
        warn: (message) => warnings.push(message),
        notify: (message) => notifications.push(message),
        now: clock.now,
      },
    );
    assert.equal(await fetchBroken, installed);
    assert.equal(warnings.length, 1);
    assert.match(warnings[0], /invalid managed-install manifest JSON/);
    assert.deepEqual(notifications, []);
  });
});

test('installManagedThriftls keeps the installed binary and notifies when a new archive fails its checksum', async () => {
  await withStorage(async (storageDir) => {
    const server = await fakeReleaseServer({ version: '1.0.0', binaryContents: '#!/bin/sh\necho v1\n' });
    const { install, clock, warnings, notifications } = installer(server, storageDir);

    const installed = await install();
    await server.publish({ version: '1.0.1', binaryContents: '#!/bin/sh\necho evil\n', manifestSHA: '0'.repeat(64) });

    clock.advance(25 * hourMs);
    assert.equal(await install(), installed);
    assert.match(await fs.readFile(installed, 'utf8'), /echo v1/);
    assert.equal(warnings.length, 1);
    assert.match(warnings[0], /checksum mismatch/);
    assert.equal(notifications.length, 1);
    assert.match(notifications[0], /thriftls_1\.0\.1_linux_amd64\.tar\.gz does not match its manifest checksum/);
    assert.match(notifications[0], /Keeping the installed thriftls 1\.0\.0\./);

    // The mismatch counts as the day's check: no repeat download or notification.
    server.fetched.length = 0;
    clock.advance(hourMs);
    await install();
    assert.deepEqual(server.fetched, []);
    assert.equal(notifications.length, 1);

    // The rejected release must not be recorded as installed: the next daily
    // check tries the download again instead of trusting the old binary as 1.0.1.
    clock.advance(24 * hourMs);
    await install();
    assert.equal(server.fetched.length, 2);
    assert.equal(notifications.length, 2);
    assert.match(await fs.readFile(installed, 'utf8'), /echo v1/);
  });
});

test('installManagedThriftls lets two windows update the same storage at once', async () => {
  await withStorage(async (storageDir) => {
    const server = await fakeReleaseServer({ version: '1.0.0', binaryContents: '#!/bin/sh\necho v1\n' });
    const { install, clock, warnings } = installer(server, storageDir);
    await install();
    await server.publish({ version: '1.0.1', binaryContents: '#!/bin/sh\necho v2\n' });

    // Each VS Code window installs from its own extension host; their file
    // operations interleave just like these concurrent calls do.
    for (let round = 0; round < 5; round++) {
      clock.advance(25 * hourMs);
      const installed = await Promise.all([install(), install(), install()]);
      for (const binary of installed) {
        assert.match(await fs.readFile(binary, 'utf8'), /echo v2/);
      }
      assert.deepEqual(warnings, []);
      assert.deepEqual((await fs.readdir(path.join(storageDir, 'managed-thriftls'))).sort(), ['current', 'last-check.json']);
      await server.publish({ version: `1.0.${round + 2}`, binaryContents: '#!/bin/sh\necho v2\n' });
    }
  });
});

test('installManagedThriftls takes over a lock left by a window that died during an update', async () => {
  await withStorage(async (storageDir) => {
    const server = await fakeReleaseServer({ version: '1.0.0', binaryContents: '#!/bin/sh\necho v1\n' });
    const lockDir = path.join(storageDir, 'managed-thriftls', 'install.lock');
    await fs.mkdir(lockDir, { recursive: true });
    const longAgo = new Date(Date.now() - 60_000);
    await fs.utimes(lockDir, longAgo, longAgo);

    const installed = await installManagedThriftls(
      { manifestURL: server.manifestURL, storageDir, platform: { os: 'linux', arch: 'amd64' } },
      { fetchBytes: (url) => server.fetchBytes(url) },
    );

    assert.match(await fs.readFile(installed, 'utf8'), /echo v1/);
    assert.deepEqual((await fs.readdir(path.join(storageDir, 'managed-thriftls'))).sort(), ['current', 'last-check.json']);
  });
});

test('installManagedThriftls restores the backup left by a window that died mid-update', async () => {
  await withStorage(async (storageDir) => {
    const server = await fakeReleaseServer({ version: '1.0.0', binaryContents: '#!/bin/sh\necho v1\n' });
    const { install, clock, warnings } = installer(server, storageDir);
    const installed = await install();
    const managedRoot = path.join(storageDir, 'managed-thriftls');
    await fs.rename(path.join(managedRoot, 'current'), path.join(managedRoot, 'backup'));

    // Within the 24 hours, the restored binary runs without a check.
    server.fetched.length = 0;
    assert.equal(await install(), installed);
    assert.deepEqual(server.fetched, []);
    assert.deepEqual((await fs.readdir(managedRoot)).sort(), ['current', 'last-check.json']);

    // Offline after the 24 hours, the restored binary is the only one there is.
    await fs.rename(path.join(managedRoot, 'current'), path.join(managedRoot, 'backup'));
    clock.advance(25 * hourMs);
    server.setOffline(true);
    assert.equal(await install(), installed);
    assert.match(await fs.readFile(installed, 'utf8'), /echo v1/);
    assert.equal(warnings.length, 1);
    assert.deepEqual((await fs.readdir(managedRoot)).sort(), ['current', 'last-check.json']);

    // Online with the same release, the restored install is reused.
    server.setOffline(false);
    await fs.rename(path.join(managedRoot, 'current'), path.join(managedRoot, 'backup'));
    server.fetched.length = 0;
    assert.equal(await install(), installed);
    assert.deepEqual(server.fetched, [server.manifestURL]);
    assert.deepEqual((await fs.readdir(managedRoot)).sort(), ['current', 'last-check.json']);
  });
});

test('assertSafeArchiveEntryPath rejects traversal and absolute paths', () => {
  for (const unsafePath of ['../evil', '/abs/path', 'C:/windows/path', '..\\evil']) {
    assert.throws(() => assertSafeArchiveEntryPath(unsafePath), /unsafe archive entry path/);
  }
  assert.doesNotThrow(() => assertSafeArchiveEntryPath('bin/thriftls'));
  assert.doesNotThrow(() => assertSafeArchiveEntryPath('thriftls'));
});

// Builds a .tar.gz from raw headers, so it can hold entries that tar.c would
// never write, such as a path with `..` or a chain of symbolic links.
function rawTarGz(entries: { path: string; type: 'File' | 'SymbolicLink'; linkpath?: string; body?: string }[]): Uint8Array {
  const blocks: Uint8Array[] = [];
  for (const entry of entries) {
    const body = Buffer.from(entry.body ?? '', 'utf8');
    const header = new tar.Header({
      path: entry.path,
      type: entry.type,
      linkpath: entry.linkpath,
      mode: 0o755,
      size: body.byteLength,
      mtime: new Date(0),
    });
    const block = Buffer.alloc(512);
    header.encode(block, 0);
    blocks.push(block, body, Buffer.alloc((512 - (body.byteLength % 512)) % 512));
  }
  blocks.push(Buffer.alloc(1024));
  return zlib.gzipSync(Buffer.concat(blocks));
}

test('installManagedThriftls refuses an archive with an entry or link that leaves the install directory', async () => {
  const binary = { path: 'bin/thriftls', type: 'File' as const, body: '#!/bin/sh\necho ok\n' };
  const archives = {
    traversal: rawTarGz([{ path: '../evil.txt', type: 'File', body: 'x' }, binary]),
    // Each link is inside the directory on its own, but esc resolves through
    // l1 to the parent of the extraction directory.
    symlinkChain: rawTarGz([
      { path: 'l1', type: 'SymbolicLink', linkpath: '.' },
      { path: 'esc', type: 'SymbolicLink', linkpath: 'l1/../outside.txt' },
      binary,
    ]),
  };

  for (const [name, archive] of Object.entries(archives)) {
    const root = await fs.mkdtemp(path.join(os.tmpdir(), 'thrift-weaver-test-install-unsafe-'));
    const storageDir = path.join(root, 'storage');
    await fs.mkdir(storageDir);
    const manifestURL = 'https://example.invalid/manifest.json';
    const archiveURL = 'https://example.invalid/thriftls_1.0.0_linux_amd64.tar.gz';
    const manifest = manifestJSON('1.0.0', {
      os: 'linux',
      arch: 'amd64',
      url: archiveURL,
      sha: sha256Hex(archive),
      size: archive.byteLength,
      filename: 'thriftls_1.0.0_linux_amd64.tar.gz',
    });
    const data = new Map<string, Uint8Array>([
      [manifestURL, Buffer.from(manifest, 'utf8')],
      [archiveURL, archive],
    ]);

    try {
      await assert.rejects(
        installManagedThriftls(
          { manifestURL, storageDir, platform: { os: 'linux', arch: 'amd64' } },
          { fetchBytes: async (url) => data.get(url) ?? assert.fail(`unexpected URL ${url}`) },
        ),
        /unsafe archive entry path|linkpath/,
        name,
      );
      await assert.rejects(fs.access(path.join(root, 'evil.txt')), name);
    } finally {
      await fs.rm(root, { recursive: true, force: true });
    }
  }
});

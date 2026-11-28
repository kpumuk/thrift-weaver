import * as assert from 'node:assert/strict';
import { test } from 'node:test';
import { buildServerArgs } from './serverArgs';

const serverDefaults = { indexWorkers: 0, maxFiles: 0, maxFileSizeMiB: 0 };

test('buildServerArgs preserves explicit server args when workspace settings use server defaults', () => {
  assert.deepEqual(buildServerArgs(['--log-level=debug'], serverDefaults), ['--log-level=debug']);
});

test('buildServerArgs appends workspace index worker flag', () => {
  assert.deepEqual(buildServerArgs(['--log-level=debug'], { ...serverDefaults, indexWorkers: 3 }), [
    '--log-level=debug',
    '--workspace-index-workers=3',
  ]);
});

test('buildServerArgs appends workspace limit flags with the size converted from MiB to bytes', () => {
  assert.deepEqual(buildServerArgs([], { ...serverDefaults, maxFiles: 50000, maxFileSizeMiB: 8.5 }), [
    '--workspace-max-files=50000',
    '--workspace-max-file-bytes=8912896',
  ]);
});

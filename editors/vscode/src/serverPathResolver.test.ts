import * as assert from 'node:assert/strict';
import { test } from 'node:test';

import { resolveServerPath } from './serverPathResolver';

test('resolveServerPath uses an existing thrift.server.path without calling managed install', async () => {
  let installCalls = 0;
  const result = await resolveServerPath(
    {
      externalPath: '  /tmp/thriftls-external  ',
      managedEnabled: true,
    },
    {
      externalPathExists: (path) => path === '/tmp/thriftls-external',
      installManaged: async () => {
        installCalls++;
        return '/tmp/thriftls-managed';
      },
    },
  );

  assert.equal(result.source, 'external');
  assert.equal(result.path, '/tmp/thriftls-external');
  assert.equal(result.missingExternalPath, undefined);
  assert.equal(installCalls, 0);
});

test('resolveServerPath uses managed install when thrift.server.path is empty', async () => {
  let existsCalls = 0;
  const result = await resolveServerPath(
    {
      externalPath: '',
      managedEnabled: true,
    },
    {
      externalPathExists: () => {
        existsCalls++;
        return true;
      },
      installManaged: async () => '/tmp/thriftls-managed',
    },
  );

  assert.equal(result.source, 'managed');
  assert.equal(result.path, '/tmp/thriftls-managed');
  assert.equal(result.missingExternalPath, undefined);
  assert.equal(existsCalls, 0);
});

test('resolveServerPath uses managed install and reports a thrift.server.path that does not exist', async () => {
  const result = await resolveServerPath(
    {
      externalPath: '/tmp/does-not-exist',
      managedEnabled: true,
    },
    {
      externalPathExists: () => false,
      installManaged: async () => '/tmp/thriftls-managed',
    },
  );

  assert.equal(result.source, 'managed');
  assert.equal(result.path, '/tmp/thriftls-managed');
  assert.equal(result.missingExternalPath, '/tmp/does-not-exist');
});

test('resolveServerPath returns none with the managed error when managed install fails', async () => {
  const managedError = new Error('network down');
  const result = await resolveServerPath(
    {
      externalPath: '/tmp/does-not-exist',
      managedEnabled: true,
    },
    {
      externalPathExists: () => false,
      installManaged: async () => {
        throw managedError;
      },
    },
  );

  assert.equal(result.source, 'none');
  assert.equal(result.path, '');
  assert.equal(result.managedError, managedError);
  assert.equal(result.missingExternalPath, '/tmp/does-not-exist');
});

test('resolveServerPath uses an existing thrift.server.path when managed install is disabled', async () => {
  const result = await resolveServerPath(
    {
      externalPath: '/tmp/thriftls-external',
      managedEnabled: false,
    },
    {
      externalPathExists: () => true,
      installManaged: async () => assert.fail('managed install must not run when disabled'),
    },
  );

  assert.equal(result.source, 'external');
  assert.equal(result.path, '/tmp/thriftls-external');
});

test('resolveServerPath returns none when no viable path exists', async () => {
  const result = await resolveServerPath(
    {
      externalPath: '/tmp/does-not-exist',
      managedEnabled: false,
    },
    {
      externalPathExists: () => false,
      installManaged: async () => assert.fail('managed install must not run when disabled'),
    },
  );

  assert.equal(result.source, 'none');
  assert.equal(result.path, '');
  assert.equal(result.missingExternalPath, '/tmp/does-not-exist');
});

import * as assert from 'node:assert/strict';
import { test } from 'node:test';
import { ErrorCodes, ResponseError } from 'vscode-jsonrpc';
import { handleFormattingRefusal } from './formattingRefusal';

const refusal = new ResponseError(-32803, 'unsafe to format (syntax_errors): file has syntax errors');

function run(method: string, error: unknown) {
  const logged: string[] = [];
  let reported = 0;
  const result = handleFormattingRefusal(method, error, null, (message) => logged.push(message), () => {
    reported++;
    throw error;
  });
  return { result, logged, reported };
}

for (const method of ['textDocument/formatting', 'textDocument/rangeFormatting']) {
  test(`a refused ${method} logs one line and returns no edits without reporting a failure`, () => {
    assert.deepEqual(run(method, refusal), {
      result: null,
      logged: [`formatting skipped (${method}): unsafe to format (syntax_errors): file has syntax errors`],
      reported: 0,
    });
  });
}

test('other formatting failures are reported as before', () => {
  const internal = new ResponseError(ErrorCodes.InternalError, 'boom');
  assert.throws(() => run('textDocument/formatting', internal), internal);
});

test('RequestFailed from requests other than formatting is reported as before', () => {
  const renameBlocked = new ResponseError(-32803, 'rename blocked');
  assert.throws(() => run('textDocument/rename', renameBlocked), renameBlocked);
});

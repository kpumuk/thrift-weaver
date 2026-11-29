// thriftls answers a formatting request it refuses as unsafe, such as a file
// with syntax errors, with LSP RequestFailed. The syntax errors are already
// shown as diagnostics, so the refusal is logged instead of shown as an error.
const requestFailedCode = -32803;

const formattingMethods = new Set([
  'textDocument/formatting',
  'textDocument/rangeFormatting',
  'textDocument/rangesFormatting',
]);

export function handleFormattingRefusal<T>(
  method: string,
  error: unknown,
  defaultValue: T,
  log: (message: string) => void,
  reportFailure: () => T,
): T {
  if (!formattingMethods.has(method) || !isRequestFailed(error)) {
    return reportFailure();
  }
  log(`formatting skipped (${method}): ${error.message}`);
  return defaultValue;
}

function isRequestFailed(error: unknown): error is { code: number; message: string } {
  return (
    typeof error === 'object' &&
    error !== null &&
    (error as { code?: unknown }).code === requestFailedCode &&
    typeof (error as { message?: unknown }).message === 'string'
  );
}

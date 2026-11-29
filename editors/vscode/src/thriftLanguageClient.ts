import type { CancellationToken } from 'vscode';
import {
  LanguageClient,
  LanguageClientOptions,
  MessageSignature,
  ServerOptions,
} from 'vscode-languageclient/node';
import { handleFormattingRefusal } from './formattingRefusal';

// The language client reports a failed request from inside the provider that
// formatting middleware calls as `next`, so the refusal is handled here.
export class ThriftLanguageClient extends LanguageClient {
  constructor(
    id: string,
    name: string,
    serverOptions: ServerOptions,
    clientOptions: LanguageClientOptions,
    private readonly logRefusal: (message: string) => void,
  ) {
    super(id, name, serverOptions, clientOptions);
  }

  override handleFailedRequest<T>(
    type: MessageSignature,
    token: CancellationToken | undefined,
    error: unknown,
    defaultValue: T,
    showNotification?: boolean,
    throwOnCancel?: boolean,
  ): T {
    return handleFormattingRefusal(type.method, error, defaultValue, this.logRefusal, () =>
      super.handleFailedRequest(type, token, error, defaultValue, showNotification, throwOnCancel),
    );
  }
}

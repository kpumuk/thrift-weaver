import * as fs from 'node:fs';
import * as vscode from 'vscode';
import {
  LanguageClient,
  LanguageClientOptions,
  ServerOptions,
  State,
  StateChangeEvent,
  Trace,
  TransportKind,
} from 'vscode-languageclient/node';
import { installManagedThriftls } from './managedInstall';
import { resolveServerPath } from './serverPathResolver';
import { buildServerArgs } from './serverArgs';
import { ThriftLanguageClient } from './thriftLanguageClient';

type TraceLevel = 'off' | 'messages' | 'verbose';

type ThriftConfig = {
  serverPath: string;
  serverArgs: string[];
  workspaceIndexWorkers: number;
  workspaceMaxFiles: number;
  workspaceMaxFileSizeMiB: number;
  lineWidth: number;
  traceServer: TraceLevel;
  managedInstallEnabled: boolean;
  managedManifestURL: string;
  managedAllowInsecureHTTP: boolean;
};

let outputChannel: vscode.LogOutputChannel | undefined;
let traceChannel: vscode.LogOutputChannel | undefined;
let client: LanguageClient | undefined;
let lifecycleChain: Promise<void> = Promise.resolve();
let warnedMissingServerPath = false;

const thriftServerPathSettingsQuery = '@ext:kpumuk.thrift-weaver-vscode thrift.server.path';
const openSettingsAction = 'Open Settings';

export async function activate(context: vscode.ExtensionContext): Promise<void> {
  outputChannel = vscode.window.createOutputChannel('Weaver for Apache Thrift', { log: true });
  traceChannel = vscode.window.createOutputChannel('Weaver for Apache Thrift LSP Trace', { log: true });
  context.subscriptions.push(outputChannel, traceChannel);

  logInfo('extension activated');

  context.subscriptions.push(
    vscode.commands.registerCommand('thrift.restartLanguageServer', async () => {
      await runLifecycleTask(async () => {
        await restartLanguageClient(context, 'manual restart');
      });
    }),
  );

  context.subscriptions.push(
    vscode.workspace.onDidChangeConfiguration((event) => {
      if (!event.affectsConfiguration('thrift')) {
        return;
      }
      void runLifecycleTask(async () => {
        logInfo('thrift configuration changed');
        await restartLanguageClient(context, 'configuration change');
      });
    }),
  );

  await runLifecycleTask(async () => {
    await startLanguageClient(context, 'activation');
  });
}

export async function deactivate(): Promise<void> {
  await runLifecycleTask(async () => {
    await stopLanguageClient('deactivation');
  });
  logInfo('extension deactivated');
  traceChannel?.dispose();
  outputChannel?.dispose();
  traceChannel = undefined;
  outputChannel = undefined;
}

async function runLifecycleTask(task: () => Promise<void>): Promise<void> {
  lifecycleChain = lifecycleChain.then(task, task);
  try {
    await lifecycleChain;
  } finally {
    lifecycleChain = lifecycleChain.catch(() => undefined);
  }
}

async function restartLanguageClient(context: vscode.ExtensionContext, reason: string): Promise<void> {
  await stopLanguageClient(`restart: ${reason}`);
  await startLanguageClient(context, reason);
}

async function startLanguageClient(context: vscode.ExtensionContext, reason: string): Promise<void> {
  const config = readThriftConfig();
  const resolved = await resolveServerPath(
    {
      externalPath: config.serverPath,
      managedEnabled: config.managedInstallEnabled,
    },
    {
      externalPathExists: fs.existsSync,
      installManaged: async () =>
        installManagedThriftls(
          {
            manifestURL: config.managedManifestURL,
            storageDir: context.globalStorageUri.fsPath,
            allowInsecureHTTP: config.managedAllowInsecureHTTP,
          },
          {
            log: (message) => logInfo(message),
            warn: (message) => logWarn(message),
            // Not awaited: the notification must not hold up starting the installed server.
            notify: (message) => void vscode.window.showWarningMessage(`Weaver for Apache Thrift: ${message}`),
          },
        ),
    },
  );

  const missingPath = resolved.missingExternalPath;
  if (missingPath !== undefined) {
    logWarn(
      `thrift.server.path is set but no file exists at ${missingPath}; ${
        config.managedInstallEnabled ? 'trying managed install instead' : 'managed install is disabled'
      }`,
    );
  }
  if (resolved.source === 'none') {
    if (resolved.managedError) {
      await notifyManagedInstallFailure(formatError(resolved.managedError), missingPath);
      logError(`language server not started (${reason}): managed install failed: ${formatError(resolved.managedError)}`);
      return;
    }
    await notifyMissingServerPath(config.managedInstallEnabled);
    logInfo(`language server not started (${reason}): no managed or external server path available`);
    return;
  }
  if (resolved.source === 'managed' && missingPath !== undefined) {
    // Not awaited: the warning must not hold up starting the managed server.
    void notifyServerPathNotFound(missingPath);
  }
  const sourceDetail =
    resolved.source === 'external'
      ? 'thrift.server.path is set; managed install skipped'
      : missingPath !== undefined
        ? 'thrift.server.path not found'
        : 'thrift.server.path is empty';

  const serverArgs = buildServerArgs(config.serverArgs, {
    indexWorkers: config.workspaceIndexWorkers,
    maxFiles: config.workspaceMaxFiles,
    maxFileSizeMiB: config.workspaceMaxFileSizeMiB,
  });
  const serverOptions: ServerOptions = {
    command: resolved.path,
    args: serverArgs,
    transport: TransportKind.stdio,
  };
  const clientOptions: LanguageClientOptions = {
    documentSelector: [{ scheme: 'file', language: 'thrift' }],
    outputChannel,
    traceOutputChannel: traceChannel,
    synchronize: {
      configurationSection: 'thrift',
      fileEvents: vscode.workspace.createFileSystemWatcher('**/*.thrift'),
    },
    initializationOptions: {
      thrift: {
        format: {
          lineWidth: config.lineWidth,
        },
      },
    },
  };

  const nextClient = new ThriftLanguageClient('thriftls', 'Thrift Language Server', serverOptions, clientOptions, logInfo);
  nextClient.onDidChangeState((event: StateChangeEvent) => {
    logInfo(`language client state: ${clientStateName(event.oldState)} -> ${clientStateName(event.newState)}`);
  });

  try {
    logInfo(
      `starting language server (${reason}, source=${resolved.source}, ${sourceDetail}): ${resolved.path}${
        serverArgs.length > 0 ? ` ${serverArgs.join(' ')}` : ''
      }`,
    );
    context.subscriptions.push(nextClient);
    await nextClient.start();
    await nextClient.setTrace(traceLevel(config.traceServer));
    client = nextClient;
    warnedMissingServerPath = false;
    logInfo('language server started');
  } catch (err) {
    logError(`language server start failed: ${formatError(err)}`);
    await notifyServerStartFailure(`Failed to start thrift language server: ${formatError(err)}`);
    try {
      await nextClient.stop();
    } catch {
      // Best effort cleanup after failed startup.
    }
  }
}

async function stopLanguageClient(reason: string): Promise<void> {
  if (!client) {
    return;
  }
  const current = client;
  client = undefined;
  try {
    logInfo(`stopping language server (${reason})`);
    await current.stop();
    logInfo('language server stopped');
  } catch (err) {
    logError(`language server stop failed: ${formatError(err)}`);
  }
}

function readThriftConfig(): ThriftConfig {
  const cfg = vscode.workspace.getConfiguration('thrift');
  const pathValue = cfg.get<string>('server.path', '').trim();
  const argsValue = cfg.get<unknown[]>('server.args', []);
  const workspaceIndexWorkersValue = cfg.get<number>('workspace.indexWorkers', 0);
  const workspaceMaxFilesValue = cfg.get<number>('workspace.maxFiles', 0);
  const workspaceMaxFileSizeMiBValue = cfg.get<number>('workspace.maxFileSizeMiB', 0);
  const lineWidthValue = cfg.get<number>('format.lineWidth', 100);
  const traceValue = cfg.get<string>('trace.server', 'off');
  const managedInstallEnabled = cfg.get<boolean>('managedInstall.enabled', true);
  const managedManifestURL = cfg.get<string>(
    'managedInstall.manifestUrl',
    'https://github.com/kpumuk/thrift-weaver/releases/latest/download/thriftls-manifest.json',
  );
  const managedAllowInsecureHTTP = cfg.get<boolean>('managedInstall.allowInsecureHttp', false);

  const serverArgs = Array.isArray(argsValue)
    ? argsValue.filter((v): v is string => typeof v === 'string')
    : [];
  const nonNegative = (value: number): number => (Number.isFinite(value) && value >= 0 ? value : 0);
  const workspaceIndexWorkers = Math.trunc(nonNegative(workspaceIndexWorkersValue));
  const workspaceMaxFiles = Math.trunc(nonNegative(workspaceMaxFilesValue));
  const workspaceMaxFileSizeMiB = nonNegative(workspaceMaxFileSizeMiBValue);
  const lineWidth = Number.isFinite(lineWidthValue) && lineWidthValue > 0 ? Math.trunc(lineWidthValue) : 100;
  const traceServer = traceValue === 'messages' || traceValue === 'verbose' ? traceValue : 'off';

  return {
    serverPath: pathValue,
    serverArgs,
    workspaceIndexWorkers,
    workspaceMaxFiles,
    workspaceMaxFileSizeMiB,
    lineWidth,
    traceServer,
    managedInstallEnabled,
    managedManifestURL: managedManifestURL.trim(),
    managedAllowInsecureHTTP,
  };
}

async function notifyMissingServerPath(managedInstallEnabled: boolean): Promise<void> {
  if (warnedMissingServerPath) {
    return;
  }
  warnedMissingServerPath = true;
  const details = managedInstallEnabled
    ? 'Managed install was enabled but no server could be installed.'
    : 'Managed install is disabled.';
  const action = await vscode.window.showWarningMessage(
    `Weaver for Apache Thrift: set \`thrift.server.path\` to a thriftls binary to enable diagnostics and formatting. ${details}`,
    openSettingsAction,
  );
  await maybeOpenThriftServerPathSettings(action);
}

async function notifyServerStartFailure(message: string): Promise<void> {
  const action = await vscode.window.showErrorMessage(message, openSettingsAction);
  await maybeOpenThriftServerPathSettings(action);
}

async function notifyManagedInstallFailure(message: string, missingPath: string | undefined): Promise<void> {
  const pathHint =
    missingPath !== undefined
      ? `No file exists at the configured thrift.server.path (${missingPath}); set it to an existing thriftls binary.`
      : 'Set thrift.server.path to a thriftls binary to use your own build instead.';
  const action = await vscode.window.showErrorMessage(
    `Weaver for Apache Thrift: managed thriftls install failed: ${message}. No language server could be started. ${pathHint}`,
    openSettingsAction,
  );
  await maybeOpenThriftServerPathSettings(action);
}

async function notifyServerPathNotFound(missingPath: string): Promise<void> {
  const action = await vscode.window.showWarningMessage(
    `Weaver for Apache Thrift: thrift.server.path is set to ${missingPath}, but no file exists there. Using the managed thriftls install instead.`,
    openSettingsAction,
  );
  await maybeOpenThriftServerPathSettings(action);
}

async function maybeOpenThriftServerPathSettings(action: string | undefined): Promise<void> {
  if (action !== openSettingsAction) {
    return;
  }
  await vscode.commands.executeCommand('workbench.action.openSettings', thriftServerPathSettingsQuery);
}

function traceLevel(value: TraceLevel): Trace {
  switch (value) {
    case 'messages':
      return Trace.Messages;
    case 'verbose':
      return Trace.Verbose;
    default:
      return Trace.Off;
  }
}

function clientStateName(state: State): string {
  switch (state) {
    case State.Starting:
      return 'starting';
    case State.Running:
      return 'running';
    case State.Stopped:
      return 'stopped';
    default:
      return `unknown(${String(state)})`;
  }
}

function formatError(err: unknown): string {
  if (err instanceof Error) {
    return err.message;
  }
  return String(err);
}

function logInfo(message: string): void {
  outputChannel?.appendLine(`[info] ${message}`);
}

function logWarn(message: string): void {
  outputChannel?.appendLine(`[warn] ${message}`);
}

function logError(message: string): void {
  outputChannel?.appendLine(`[error] ${message}`);
}

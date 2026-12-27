import * as path from 'path';
import * as vscode from 'vscode';

// Keep the language client compatible with the extension's VS Code 1.89 floor.
// Newer extension hosts expose this additional API at runtime.
interface McpApi {
  McpStdioServerDefinition?: new (
    label: string, command: string, args: string[], env: Record<string, string>, version: string
  ) => { label: string; command: string; args: string[] };
  lm?: {
    registerMcpServerDefinitionProvider?: (id: string, provider: {
      onDidChangeMcpServerDefinitions: vscode.Event<void>;
      provideMcpServerDefinitions(): Promise<{ label: string; command: string; args: string[] }[]>;
    }) => vscode.Disposable;
  };
}

export function registerTusk(
  context: vscode.ExtensionContext,
  ensureExecutable: (file: string, platform: NodeJS.Platform) => Promise<void>,
  log: vscode.OutputChannel,
): void {
  const { lm, McpStdioServerDefinition: Definition } = vscode as typeof vscode & McpApi;
  if (!Definition || !lm?.registerMcpServerDefinitionProvider) {
    return;
  }
  const changed = new vscode.EventEmitter<void>();
  const command = context.asAbsolutePath(path.join('bin', `${process.platform}-${process.arch}`,
    process.platform === 'win32' ? 'tusk-mcp.exe' : 'tusk-mcp'));
  context.subscriptions.push(
    changed,
    vscode.workspace.onDidChangeWorkspaceFolders(() => changed.fire()),
    vscode.workspace.onDidGrantWorkspaceTrust(() => changed.fire()),
    vscode.workspace.onDidChangeConfiguration(event => {
      if (event.affectsConfiguration('phpstrom.mcp.enabled')) {
        changed.fire();
      }
    }),
    lm.registerMcpServerDefinitionProvider('phpstrom.tusk', {
      onDidChangeMcpServerDefinitions: changed.event,
      async provideMcpServerDefinitions() {
        if (!vscode.workspace.isTrusted || !vscode.workspace.getConfiguration('phpstrom').get('mcp.enabled', true)) {
          return [];
        }
        const folders = (vscode.workspace.workspaceFolders ?? []).filter(folder =>
          folder.uri.scheme === 'file' || (folder.uri.scheme === 'vscode-remote' && vscode.env.remoteName));
        if (!folders.length) {
          return [];
        }
        try {
          await ensureExecutable(command, process.platform);
        } catch (err) {
          log.appendLine(`[phpstrom] Cannot prepare bundled Tusk MCP server: ${String(err)}`);
          return [];
        }
        return folders.map(folder => new Definition(
          folders.length === 1 ? 'Tusk' : `Tusk ${folder.index + 1} (${folder.name})`,
          command, ['-root', folder.uri.fsPath, '-watch'], {}, context.extension.packageJSON.version,
        ));
      },
    }),
  );
}

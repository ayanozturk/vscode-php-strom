import assert from 'node:assert/strict';
import { realpath, writeFile } from 'node:fs/promises';
import * as path from 'node:path';
import * as vscode from 'vscode';

function diagnosticsFor(uri: vscode.Uri, name: string): vscode.Diagnostic[] {
  return vscode.languages.getDiagnostics(uri).filter((diagnostic) => diagnostic.message.includes(name));
}

async function waitFor<T>(
  label: string,
  condition: () => T | undefined | Promise<T | undefined>,
  interval = 50,
): Promise<T> {
  const deadline = Date.now() + 20_000;
  while (Date.now() < deadline) {
    const value = await condition();
    if (value !== undefined) {
      return value;
    }
    await new Promise((resolve) => setTimeout(resolve, interval));
  }
  throw new Error(`Timed out waiting for ${label}`);
}

async function openPhp(workspace: string, filename: string, source: string): Promise<vscode.TextEditor> {
  const file = path.join(workspace, filename);
  await writeFile(file, source);
  const document = await vscode.workspace.openTextDocument(file);
  assert.equal(document.languageId, 'php');
  assert.equal(document.eol, vscode.EndOfLine.CRLF);
  return await vscode.window.showTextDocument(document);
}

// The dev types intentionally track 1.89, which predates the native MCP API.
async function checkNativeMcp(): Promise<void> {
  const { lm, McpStdioServerDefinition } = vscode as typeof vscode & {
    McpStdioServerDefinition?: unknown;
    lm?: {
      registerMcpServerDefinitionProvider?: unknown;
      readonly tools?: readonly { name: string; description: string }[];
    };
  };
  assert.equal(typeof McpStdioServerDefinition, 'function');
  assert.equal(typeof lm?.registerMcpServerDefinitionProvider, 'function');
  assert.ok(lm?.tools, 'expected the real host language-model tool registry');
  assert.ok(vscode.workspace.isTrusted, 'expected the isolated fixture workspace to be trusted');

  // The pinned desktop host exposes the same start action as its MCP server menu.
  // Identify just this extension's server rather than starting any other provider.
  // The fresh profile has no cached tool list or separately configured MCP server.
  const server = 'aossoftware.phpstrom/Tusk';
  const projectTool = () => lm.tools?.find((tool) => (
    tool.name.includes('tusk_project_symbols') &&
    tool.description.includes('Search declarations across the PHP project.')
  ));
  const tool = await waitFor('live Tusk project tools from the installed VSIX', async () => {
    if (!projectTool()) {
      await vscode.commands.executeCommand('workbench.mcp.startServer', server, { promptType: 'never' });
    }
    return projectTool();
  }, 250);
  console.log(`VS Code ${vscode.version} discovered the bundled Tusk MCP project tool: ${tool.name}`);

  await vscode.workspace.getConfiguration('phpstrom').update('mcp.enabled', false, vscode.ConfigurationTarget.Workspace);
  await waitFor('Tusk project tools to be removed after MCP opt-out', () => projectTool() ? undefined : true);
  console.log('Installed VSIX native MCP smoke passed: live tool discovery and workspace opt-out.');
}

export async function run(): Promise<void> {
  assert.equal(vscode.version, process.env.PHPSTROM_TEST_HOST_VERSION, 'must run on the pinned desktop host');
  const installedPath = process.env.PHPSTROM_TEST_INSTALLED_PATH;
  assert.ok(installedPath, 'expected the packaged extension install location');
  const extension = vscode.extensions.getExtension('AOSSoftware.phpstrom');
  assert.ok(extension, 'PHP Strom must be available in the real VS Code extension host');
  assert.equal(await realpath(extension.extensionPath), await realpath(installedPath), 'must exercise the installed VSIX');
  await extension.activate();
  assert.ok(extension.isActive);

  const workspace = vscode.workspace.workspaceFolders?.[0]?.uri.fsPath;
  assert.ok(workspace, 'expected the isolated fixture workspace');

  const prefix = ' '.repeat(65_536);
  const mixed = await openPhp(workspace, 'mixed.php', `<?php\r\n/*🙂*/\r\n${prefix}missing_call();\r\n`);
  const uri = mixed.document.uri;
  const diagnostic = await waitFor('mixed CRLF file diagnostic', () => diagnosticsFor(uri, 'missing_call')[0]);
  assert.ok(diagnostic.range.isEqual(new vscode.Range(2, prefix.length, 2, prefix.length + 14)));

  assert.ok(await mixed.edit((builder) => {
    builder.replace(new vscode.Range(2, 0, 2, mixed.document.lineAt(2).text.length), 'strlen("ok");');
  }));
  await waitFor('edited diagnostic to clear', () => diagnosticsFor(uri, 'missing_call').length === 0 ? true : undefined);

  await vscode.commands.executeCommand('phpstrom.restartServer');
  const unicodePrefix = '"🙂"; /*a*/ ';
  const unicode = await openPhp(workspace, 'unicode.php', `<?php\r\n${unicodePrefix}other_missing();\r\n`);
  const afterRestart = await waitFor('Unicode diagnostic after server restart', () => (
    diagnosticsFor(unicode.document.uri, 'other_missing')[0]
  ));
  assert.equal(afterRestart.range.start.line, 1);
  assert.equal(afterRestart.range.start.character, unicodePrefix.length);

  console.log(`Installed VSIX smoke passed on VS Code ${vscode.version}: activation, CRLF/UTF-16 positions, edit clearing and server restart.`);
  if (process.env.PHPSTROM_TEST_NATIVE_MCP === '1') {
    await checkNativeMcp();
  }
}

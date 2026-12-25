const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const { runInNewContext } = require('node:vm');
const path = require('node:path');
const manifest = require('../package.json');

function load(api) {
  const exports = {};
  runInNewContext(readFileSync(require.resolve('../out/client/mcp.js'), 'utf8'), {
    exports, process, require: name => name === 'vscode' ? api : require(name),
  });
  return exports.registerTusk;
}

test('older VS Code hosts keep language support', () => {
  load({})({}, null, null);
});

test('trusted folders use only the packaged server and support opt-out', async () => {
  let provider, enabled = true, changes = 0;
  const listeners = {};
  const subscribe = name => listener => { listeners[name] = listener; return { dispose() {} }; };
  const workspace = {
    isTrusted: false,
    workspaceFolders: ['project one', 'project two'].map((name, index) =>
      ({ name, index, uri: { scheme: 'file', fsPath: '/work/' + name } })),
    getConfiguration: () => ({ get: key => key === 'mcp.enabled' && enabled }),
    onDidGrantWorkspaceTrust: subscribe('trust'),
    onDidChangeWorkspaceFolders: subscribe('folders'),
    onDidChangeConfiguration: subscribe('config'),
  };
  const register = load({
    workspace,
    EventEmitter: class { fire() { changes++; } },
    McpStdioServerDefinition: class {
      constructor(label, command, args) { Object.assign(this, { label, command, args }); }
    },
    lm: { registerMcpServerDefinitionProvider(id, value) {
      assert.equal(id, manifest.contributes.mcpServerDefinitionProviders[0].id);
      provider = value;
    } },
  });
  const context = { subscriptions: [], extension: { packageJSON: manifest }, asAbsolutePath: file => path.join('/ext', file) };
  register(context, async () => {}, console);
  const get = () => provider.provideMcpServerDefinitions();
  assert.equal((await get()).length, 0);
  workspace.isTrusted = true;
  listeners.trust();
  const definitions = await get();
  assert.equal(definitions.length, 2);
  assert.notEqual(definitions[0].label, definitions[1].label);
  assert.equal(definitions[0].command, path.join('/ext/bin', process.platform + '-' + process.arch,
    process.platform === 'win32' ? 'tusk-mcp.exe' : 'tusk-mcp'));
  assert.deepEqual([...definitions[0].args], ['-root', '/work/project one', '-watch']);
  enabled = false;
  listeners.config({ affectsConfiguration: name => name === 'phpstrom.mcp.enabled' });
  assert.equal((await get()).length, 0);
  enabled = true;
  workspace.workspaceFolders = [];
  listeners.folders();
  assert.equal((await get()).length, 0);
  assert.equal(changes, 3);
});

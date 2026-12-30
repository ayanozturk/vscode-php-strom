const assert = require('node:assert/strict');
const { test } = require('node:test');
const { readFileSync } = require('node:fs');
const { runInNewContext } = require('node:vm');
const path = require('node:path');
const os = require('node:os');

const extensionCode = readFileSync(path.join(__dirname, '../out/extension.js'), 'utf8');
const a = phpDocument('a.php');
const b = phpDocument('b.php');
const unsupported = phpDocument('template.phtml');
const State = { Stopped: 1, Running: 2, Starting: 3 };

function phpDocument(name) {
  return {
    languageId: 'php',
    fileName: '/fixture/' + name,
    uri: { scheme: 'file', toString: () => 'file:///fixture/' + name },
  };
}

// Exercise the actual compiled activate() and its registered client callbacks.
// The editor, language client transport, and timers are mocked so notification
// interleavings are deterministic without relying on a real host's timing.
async function activate() {
  let rawSave;
  let languageClient;
  const commands = new Map();
  const items = [];
  const diagnostics = [];
  const sends = [];
  const timers = new Set();
  const disposable = () => ({ dispose() {} });
  const vscode = {
    extensions: { all: [] },
    StatusBarAlignment: { Left: 1 },
    commands: {
      registerCommand(name, fn) { commands.set(name, fn); return disposable(); },
    },
    workspace: {
      getConfiguration: () => ({ get: (_, fallback) => fallback, inspect: () => undefined }),
      createFileSystemWatcher: disposable,
      onDidChangeConfiguration: disposable,
      onDidSaveTextDocument(fn) { rawSave = fn; return disposable(); },
    },
    window: {
      createOutputChannel: () => ({ appendLine() {} }),
      createTreeView: disposable,
      createStatusBarItem() {
        const item = { visible: false, show() { this.visible = true; }, hide() { this.visible = false; } };
        items.push(item);
        return item;
      },
    },
  };
  class LanguageClient {
    constructor(_id, _name, _server, options) {
      this.middleware = options.middleware;
      this.handlers = new Map();
      this.state = State.Stopped;
      languageClient = this;
    }
    onNotification(name, callback) { this.handlers.set(name, callback); }
    onDidChangeState(callback) { this.onState = callback; return disposable(); }
    setState(newState) {
      const oldState = this.state;
      this.state = newState;
      if (oldState !== newState) this.onState?.({ oldState, newState });
    }
    async start() {
      this.setState(State.Starting);
      this.setState(State.Running);
    }
    async stop() { this.setState(State.Stopped); }
    sendNotification() {}
  }
  const modules = {
    path, os, vscode,
    'fs/promises': { access: async () => {}, constants: { X_OK: 1 } },
    'vscode-languageclient/node': { LanguageClient, State },
    './client/mcp.js': { registerTusk() {} },
    './client/diagnosticsView.js': {
      openDiagnosticNode() {},
      ProjectDiagnosticsTreeProvider: class {
        setView() {}
        updateDiagnostics(uri, values) { diagnostics.push([String(uri), values]); }
        clear() {}
      },
    },
    './client/helpers.js': {
      formatBytes() {}, formatDuration() {}, formatRate() {},
      isPotentialPhpConflict: () => false,
      mergeExcludePatterns: (...args) => args.flat(),
    },
    './client/quickConfigView.js': {
      QuickConfigTreeProvider: class {
        onDidChangeAnalysisLevel() { return disposable(); }
        getWorkspaceScanOnStart() { return false; }
      },
    },
  };
  const exports = {};
  runInNewContext(extensionCode, {
    exports,
    require(name) {
      assert.ok(Object.hasOwn(modules, name), 'unexpected dependency: ' + name);
      return modules[name];
    },
    setTimeout(callback, ms) {
      const timer = { callback, ms };
      timers.add(timer);
      return timer;
    },
    clearTimeout: timer => timers.delete(timer),
  }, { filename: 'out/extension.js' });
  await exports.activate({ subscriptions: [], asAbsolutePath: file => file,
    extensionPath: '/extension', globalStorageUri: { fsPath: '/storage' } });
  return {
    async save(document, { delivered = true, fail = false, wait } = {}) {
      rawSave?.(document);
      if (!delivered) return;
      const next = async value => {
        await wait;
        if (fail) throw new Error('synthetic send failure');
        sends.push(value.uri.toString());
      };
      const middleware = languageClient.middleware.didSave;
      return middleware ? middleware(document, next) : next(document);
    },
    publish(document, values = []) {
      let passed = false;
      languageClient.middleware.handleDiagnostics(document.uri, values, () => { passed = true; });
      assert.ok(passed, 'diagnostics still reach the language client');
    },
    ack(document, published, session = languageClient) {
      session.handlers.get('phpstrom/saveAnalysisFinished')({ uri: document.uri.toString(), published });
    },
    session: () => languageClient,
    async reconnect() {
      // vscode-languageclient 9.0.1 maps an unexpected close to Stopped
      // before restarting the transport on the same LanguageClient object.
      languageClient.setState(State.Stopped);
      await languageClient.start();
    },
    item: items[1],
    diagnostics, sends, timers,
    restart: () => commands.get('phpstrom.restartServer')(),
    deactivate: () => exports.deactivate(),
  };
}
function busy(s) { return s.item.visible && /sync~spin/.test(s.item.text); }
function settled(s) { return s.item.visible && !busy(s); }

test('one diagnostics result and acknowledgement cannot finish two saves of the same file', async t => {
  const s = await activate();
  t.after(s.deactivate);
  await s.save(a);
  await s.save(a);
  s.publish(a, [{ message: 'first save result' }]);
  s.ack(a, true);
  assert.ok(busy(s), 'the second save is still pending');
  s.ack(a, false);
  assert.ok(settled(s));
  assert.match(s.item.text, /Save analysis finished/, 'a non-published result must not claim diagnostics were updated');
  assert.equal(s.sends.length, 2);
});

test('workspace and editor diagnostics cannot consume another file save', async t => {
  const s = await activate();
  t.after(s.deactivate);
  await s.save(a);
  await s.save(b);
  s.publish(b, [{ message: 'workspace scan, not a save acknowledgement' }]);
  s.ack(a, false);
  assert.ok(busy(s), 'b still needs its own acknowledgement');
  s.publish(b);
  s.ack(b, true);
  assert.ok(settled(s));
  assert.equal(s.diagnostics.length, 2);
});

test('only saves delivered by the language client count; a rejected send clears its pending state', async t => {
  const s = await activate();
  t.after(s.deactivate);
  await s.save(unsupported, { delivered: false });
  assert.equal(s.item.visible, false, 'a file excluded by the selector must not start analysis');
  await s.save(a);
  s.publish(a);
  s.ack(a, true);
  assert.ok(settled(s));
  await assert.rejects(s.save(b, { fail: true }), /synthetic send failure/);
  assert.ok(settled(s));
  assert.match(s.item.text, /could not be sent/);
});

test('a restart resets pending saves and hide timers', async t => {
  const s = await activate();
  t.after(s.deactivate);
  await s.save(a);
  s.ack(a, true);
  assert.equal(s.timers.size, 1);
  await s.save(b);
  assert.equal(s.timers.size, 0);
  await s.restart();
  assert.equal(s.item.visible, false);
  s.ack(b, true);
  assert.equal(s.item.visible, false);
  await s.save(a);
  s.publish(a);
  s.ack(a, true);
  assert.ok(settled(s));
});

test('automatic reconnect clears lost acknowledgements and stale send errors on the same client', async t => {
  const s = await activate();
  t.after(s.deactivate);
  const session = s.session();
  await s.save(a);
  let release;
  const wait = new Promise(resolve => { release = resolve; });
  const failed = assert.rejects(s.save(b, { wait, fail: true }), /synthetic send failure/);
  assert.ok(busy(s));

  await s.reconnect();
  assert.equal(s.session(), session, 'automatic reconnect reuses the client object');
  assert.equal(s.item.visible, false, 'a dead transport cannot finish its outstanding saves');

  await s.save(b);
  release();
  await failed;
  assert.ok(busy(s), 'a rejected send from the closed transport must not finish the new save');
  s.ack(b, true);
  assert.ok(settled(s), 'new saves must settle without an acknowledgement from the old server');
});

test('an acknowledgement from a manually replaced client cannot finish a new save', async t => {
  const s = await activate();
  t.after(s.deactivate);
  const session = s.session();
  await s.save(a);
  await s.restart();
  assert.notEqual(s.session(), session);
  await s.save(a);
  s.ack(a, true, session);
  assert.ok(busy(s));
  s.ack(a, true);
  assert.ok(settled(s));
});

test('seeded mixed save, diagnostics, acknowledgement, and restart bursts track pending counts', async () => {
  const documents = [a, b, phpDocument('c.php'), phpDocument('d.php')];
  let seed = 0x6a3f1821;
  const random = () => { seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0; return seed; };
  for (let round = 0; round < 50; round++) {
    const s = await activate();
    const n = new Array(documents.length).fill(0);
    try {
      for (let step = 0; step < 200; step++) {
        const k = (random() >>> 12) % documents.length;
        const document = documents[k];
        const verb = (random() >>> 8) % 10;
        switch (verb) {
          case 0: case 1: case 2:
            await s.save(document);
            n[k]++;
            break;
          case 3:
            await s.save(unsupported, { delivered: false });
            break;
          case 4: case 5:
            s.publish(document, [{ message: 'workspace or editor diagnostic' }]);
            break;
          case 6: case 7:
            if (n[k] > 0) {
              const published = (random() >>> 4) % 2 !== 0;
              if (published) s.publish(document);
              s.ack(document, published);
              n[k]--;
            }
            break;
          case 8:
            await assert.rejects(s.save(document, { fail: true }), /synthetic send failure/);
            break;
          case 9:
            await s.restart();
            n.fill(0);
            break;
        }
        assert.equal(busy(s), n.some(value => value > 0), 'round=' + round + ' step=' + step + ' verb=' + verb);
      }
      for (let k = 0; k < n.length; k++) {
        while (n[k] > 0) { s.ack(documents[k], false); n[k]--; }
      }
      assert.ok(!busy(s));
    } finally {
      await s.deactivate();
    }
  }
});

import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdir, mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import * as path from 'node:path';
import { downloadAndUnzipVSCode, resolveCliPathFromVSCodeExecutablePath, runTests } from '@vscode/test-electron';

const version = '1.89.1';
const mcpHostVersion = '1.151.1';
const checkout = path.resolve(__dirname, '../..');
const extensionTestsPath = path.resolve(__dirname, './suite');

async function runInstalledVsix(vsix: string, hostVersion: string, testMcp = false): Promise<void> {
  const scratch = await mkdtemp(path.join(tmpdir(), 'phpstrom-vsix-smoke-'));
  try {
    const { version: extensionVersion } = JSON.parse(await readFile(path.join(checkout, 'package.json'), 'utf8')) as {
      version: string;
    };
    const executable = await downloadAndUnzipVSCode(hostVersion);
    const cli = resolveCliPathFromVSCodeExecutablePath(executable);
    const extensions = path.join(scratch, 'extensions');
    const profile = ['--user-data-dir', path.join(scratch, 'profile'), '--extensions-dir', extensions];
    const cliOutput = execFileSync(cli, [...profile, '--install-extension', path.resolve(vsix)], {
      encoding: 'utf8',
      timeout: 60_000,
    });
    console.log(cliOutput);
    const installed = execFileSync(cli, [...profile, '--list-extensions', '--show-versions'], {
      encoding: 'utf8',
      timeout: 60_000,
    }).trim().toLowerCase();
    assert.equal(installed, `aossoftware.phpstrom@${extensionVersion}`);
    const dirs = (await readdir(extensions, { withFileTypes: true })).filter((entry) => entry.isDirectory());
    assert.equal(dirs.length, 1, 'expected only the archive-installed extension');
    const extensionDevelopmentPath = path.join(extensions, dirs[0].name);

    const workspace = path.join(scratch, 'workspace');
    await mkdir(path.join(workspace, '.vscode'), { recursive: true });
    await writeFile(path.join(workspace, '.vscode', 'settings.json'), JSON.stringify({
      'phpstrom.diagnostics.run': 'onType',
      'phpstrom.diagnostics.analysis.level': 5,
      'php.validate.enable': false,
      'files.eol': '\r\n',
    }));

    // VS Code runs the test harness in its development host, but the only
    // extension path points to the archive installed by the real CLI above.
    await runTests({
      vscodeExecutablePath: executable,
      extensionDevelopmentPath,
      extensionTestsPath: path.join(extensionTestsPath, 'installedVsix.test.js'),
      extensionTestsEnv: {
        PHPSTROM_TEST_INSTALLED_PATH: extensionDevelopmentPath,
        PHPSTROM_TEST_HOST_VERSION: hostVersion,
        PHPSTROM_TEST_NATIVE_MCP: testMcp ? '1' : '0',
      },
      launchArgs: [
        workspace, ...profile, '--disable-extension', 'vscode.php-language-features',
        // This fresh profile contains only the installed VSIX and a synthetic PHP fixture.
        ...(testMcp ? ['--disable-workspace-trust'] : []),
      ],
    });
  } finally {
    await rm(scratch, { recursive: true, force: true });
  }
}

async function main(): Promise<void> {
  const vsix = process.env.PHPSTROM_TEST_VSIX;
  if (vsix) {
    await runInstalledVsix(vsix, version);
    await runInstalledVsix(vsix, mcpHostVersion, true);
    return;
  }
  await runTests({
    version,
    extensionDevelopmentPath: checkout,
    extensionTestsPath,
    launchArgs: ['--disable-extensions'],
  });
}

void main().catch((error: unknown) => {
  console.error('Failed to run the VS Code extension smoke test:', error);
  process.exitCode = 1;
});

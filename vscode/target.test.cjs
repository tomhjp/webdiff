'use strict';

const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { Cancelled, plain, pushDetail, runAix, sameHost, sshTarget } = require('./target.js');

test('sshTarget', () => {
  const hex = (o) => Buffer.from(JSON.stringify(o)).toString('hex');
  const cases = [
    [{ scheme: 'vscode-remote', authority: 'ssh-remote+slop', path: '/home/ubuntu/ai/wt/x/y' }, { host: 'slop', path: '/home/ubuntu/ai/wt/x/y' }],
    [{ scheme: 'vscode-remote', authority: 'ssh-remote+ubuntu%40slop', path: '/a' }, { host: 'ubuntu@slop', path: '/a' }],
    [{ scheme: 'vscode-remote', authority: 'ssh-remote+' + hex({ hostName: 'slop', user: 'ubuntu' }), path: '/a' }, { host: 'ubuntu@slop', path: '/a' }],
    // A host name that is only hex digits.
    [{ scheme: 'vscode-remote', authority: 'ssh-remote+beef', path: '/a' }, { host: 'beef', path: '/a' }],
    [{ scheme: 'vscode-remote', authority: 'dev-container+abc', path: '/a' }, null],
    [{ scheme: 'file', authority: '', path: '/a' }, null],
  ];
  for (const [uri, want] of cases) {
    assert.deepStrictEqual(sshTarget(uri), want, JSON.stringify(uri));
  }
  assert.throws(() =>
    sshTarget({ scheme: 'vscode-remote', authority: 'ssh-remote+' + hex({ hostName: 'slop', port: 2222 }), path: '/a' }),
  );
});

test('sameHost', () => {
  assert.ok(sameHost('ubuntu@Slop', 'slop'));
  assert.ok(!sameHost('slop', 'tom-llm-sandbox'));
});

test('plain removes Markdown links and control characters', () => {
  assert.strictEqual(plain('see [here](command:workbench.action.terminal.new)'), 'see (here)(command:workbench.action.terminal.new)');
  assert.strictEqual(plain('a\nb\u001b[31m'), 'a b (31m');
  assert.strictEqual(plain(undefined), '');
  assert.strictEqual(plain('x'.repeat(400)).length, 301);
});

test('pushDetail', () => {
  const d = pushDetail({
    branch: 'tomhjp/x',
    old: '',
    base: 'main',
    count: 2,
    commits: [{ sha: 'abc', subject: 'fix [it](command:x)' }],
    files: [{ status: 'M', path: '.github/workflows/ci.yml' }],
    workflows: true,
  });
  assert.match(d, /tomhjp\/x is a new branch/);
  assert.match(d, /abc fix \(it\)\(command:x\)/);
  assert.match(d, /… and 1 more/);
  assert.match(d, /WARNING/);
});

// fakeAix writes a program that acts as "aix -json push": it writes a
// plan with a code, reads the code from stdin, and writes a result only
// if the code is right.
function fakeAix(t) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'aix-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const prog = path.join(dir, 'aix');
  fs.writeFileSync(
    prog,
    `#!/usr/bin/env node
if (process.argv[2] !== '-json') { process.exit(2) }
console.log(JSON.stringify({ action: 'push', plan: { count: 1 }, code: '4321' }));
let input = '';
process.stdin.on('data', (d) => { input += d });
process.stdin.on('end', () => {
  if (input.trim() !== '4321') { console.error('stopped'); process.exit(1) }
  console.log(JSON.stringify({ result: { ok: true } }));
});
`,
    { mode: 0o700 },
  );
  return prog;
}

test('runAix gives the code only after the user confirms', async (t) => {
  const prog = fakeAix(t);
  let seen;
  const res = await runAix(prog, ['push'], async (msg) => {
    seen = msg;
    return true;
  });
  assert.deepStrictEqual(res, { ok: true });
  assert.deepStrictEqual(seen.plan, { count: 1 });

  await assert.rejects(
    runAix(prog, ['push'], async () => false),
    (e) => e instanceof Cancelled,
  );
  await assert.rejects(runAix(path.join(os.tmpdir(), 'no-such-aix'), [], async () => true), /Cannot find/);
});

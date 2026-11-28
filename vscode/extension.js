// @ts-check
'use strict';

// This extension runs on the computer of the user, also in a
// Remote-SSH window ("extensionKind": ["ui"] in package.json). It is a
// UI for aix, the laptop CLI of webdiff: it runs "aix -json", and aix
// does all the actions with the credentials of this computer.
//
// The remote host (the sandbox) is not trusted (see docs/security.md in
// webdiff). The user starts each action from the command palette. aix
// gets the sandbox and the GitHub repos from its own config, checks all
// values, and gets the facts of the plan on this computer. aix does the
// action only when the extension gives it the code of the plan, and the
// extension does that only after the user clicks in a modal dialog.
// Text from the sandbox goes through plain() before VS Code shows it.

const vscode = require('vscode');
const { Cancelled, plain, pushDetail, runAix, sameHost, sshTarget } = require('./target');

/** @type {vscode.OutputChannel | undefined} */
let output;

/** @param {vscode.ExtensionContext} context */
function activate(context) {
  output = vscode.window.createOutputChannel('aix');
  context.subscriptions.push(
    output,
    vscode.commands.registerCommand('aix.sendToGitHub', () => report(sendToGitHub())),
    vscode.commands.registerCommand('aix.fetchFromGitHub', () => report(fetchFromGitHub())),
    vscode.commands.registerCommand('aix.browse', () => report(aix('aix: opening webdiff', ['browse']))),
  );
  if (vscode.env.remoteName === 'ssh-remote') {
    warnUnsafeSettings();
  }
}

/**
 * warnUnsafeSettings shows a warning if a setting lets the remote host
 * use the credentials of this computer, or opens ports of the remote
 * host on this computer.
 */
function warnUnsafeSettings() {
  const unsafe = [];
  if (vscode.workspace.getConfiguration('git').get('githubAuthentication', true)) {
    unsafe.push('git.githubAuthentication');
  }
  if (vscode.workspace.getConfiguration('git').get('terminalAuthentication', true)) {
    unsafe.push('git.terminalAuthentication');
  }
  if (vscode.workspace.getConfiguration('remote').get('autoForwardPorts', true)) {
    unsafe.push('remote.autoForwardPorts');
  }
  if (unsafe.length === 0) {
    return;
  }
  vscode.window
    .showWarningMessage(
      `aix: the remote host is not trusted. Turn off ${unsafe.join(', ')} in your user settings: they let the remote host use the credentials or the ports of this computer.`,
      'Open Settings',
    )
    .then((v) => {
      if (v) {
        vscode.commands.executeCommand('workbench.action.openSettings', unsafe.map((k) => '@id:' + k).join(' '));
      }
    });
}

function deactivate() {}

/** @param {Thenable<any>} p */
async function report(p) {
  try {
    await p;
  } catch (e) {
    if (e instanceof Cancelled) {
      return;
    }
    // The message can have text from the sandbox. Show all of it in
    // the output channel, and a plain form in the notification.
    const msg = e instanceof Error ? e.message : String(e);
    output?.appendLine(msg);
    vscode.window.showErrorMessage(plain(msg));
  }
}

/**
 * aix runs "aix -json <args>" with a progress notification, and
 * returns its result. confirmPlan shows the plan of an action and
 * returns true if the user confirms it.
 *
 * @param {string} title
 * @param {string[]} args
 * @param {(msg: any) => Promise<boolean>} [confirmPlan]
 * @returns {Thenable<any>}
 */
function aix(title, args, confirmPlan) {
  const program = vscode.workspace.getConfiguration('aix').get('path', 'aix') || 'aix';
  return vscode.window.withProgress(
    {
      location: vscode.ProgressLocation.Notification,
      title,
      cancellable: true,
    },
    (_progress, token) =>
      runAix(program, args, confirmPlan || (async () => false), (kill) => token.onCancellationRequested(kill)),
  );
}

/**
 * pickTarget returns the path of the workspace folder to use, on the
 * sandbox of aix. It prefers the folder of the active editor.
 *
 * @returns {Promise<string>}
 */
async function pickTarget() {
  const folders = (vscode.workspace.workspaceFolders || []).filter((f) => sshTarget(f.uri) !== null);
  if (folders.length === 0) {
    throw new Error('Open a folder in a Remote-SSH window first.');
  }
  let folder;
  const active = vscode.window.activeTextEditor;
  if (active) {
    const f = vscode.workspace.getWorkspaceFolder(active.document.uri);
    if (f && folders.includes(f)) {
      folder = f;
    }
  }
  if (!folder && folders.length === 1) {
    folder = folders[0];
  }
  if (!folder) {
    folder = await vscode.window.showWorkspaceFolderPick({
      placeHolder: 'Checkout',
    });
    if (!folder) {
      throw new Cancelled();
    }
  }
  const target = sshTarget(folder.uri);
  if (!target) {
    throw new Error(`${folder.name} is not in a Remote-SSH window.`);
  }
  // aix takes the sandbox only from its config, so it must be the host
  // of this window.
  const where = await aix('aix: finding the sandbox', ['where']);
  if (!sameHost(target.host, where.host)) {
    throw new Error(
      `This window is on ${target.host}, but aix uses the sandbox ${plain(where.host)}. Set "host ${target.host}" in ~/.config/aix/config.`,
    );
  }
  return target.path;
}

/**
 * askBranch asks for the name of the branch on GitHub.
 *
 * @param {string} prompt
 * @param {string} value
 * @returns {Promise<string>}
 */
async function askBranch(prompt, value) {
  const branch = await vscode.window.showInputBox({
    title: prompt,
    prompt: 'Name of the branch on GitHub',
    value,
    validateInput: (v) => (v.trim() ? undefined : 'Type a branch name'),
  });
  if (branch === undefined) {
    throw new Cancelled();
  }
  return branch.trim();
}

/**
 * modal shows a modal dialog and returns true if the user clicks
 * button.
 *
 * @param {string} message
 * @param {string} detail
 * @param {string} button
 */
async function modal(message, detail, button) {
  const v = await vscode.window.showInformationMessage(message, { modal: true, detail }, button);
  return v === button;
}

async function sendToGitHub() {
  const dir = await pickTarget();
  // aix checked the repo against its config. The branch and HEAD come
  // from the sandbox: they are only suggestions, and aix push checks
  // them again.
  const info = await aix('aix: reading the checkout', ['info', dir]);
  const branch = await askBranch(`Push to ${info.repo}`, plain(info.branch));
  const res = await aix(`aix: preparing the push of ${branch}`, ['push', info.repo, branch, dir, info.head], (msg) =>
    modal(`Push ${msg.plan.count} commit${msg.plan.count === 1 ? '' : 's'} to ${msg.plan.repo} branch ${msg.plan.branch}?`, pushDetail(msg.plan), 'Push'),
  );
  const open = await vscode.window.showInformationMessage(
    `Pushed ${plain(res.head).slice(0, 10)} to ${plain(res.repo)} branch ${plain(res.branch)}.`,
    'Open on GitHub',
  );
  if (open) {
    vscode.env.openExternal(vscode.Uri.parse(res.compareURL));
  }
}

async function fetchFromGitHub() {
  const dir = await pickTarget();
  const info = await aix('aix: reading the checkout', ['info', dir]);
  const branch = await askBranch(`Copy from ${info.repo}`, plain(info.branch));
  const res = await aix(`aix: fetching ${branch} from GitHub`, ['pull', info.repo, branch, dir], (msg) =>
    modal(
      `Copy ${msg.plan.repo} branch ${msg.plan.branch} to the sandbox?`,
      `${plain(msg.plan.head).slice(0, 12)} ${plain(msg.plan.subject)}\n\nIt goes to ${plain(msg.plan.ref)} in ${plain(msg.plan.dir)}. The checkout does not change.`,
      'Copy',
    ),
  );
  vscode.window.showInformationMessage(`Copied ${plain(res.branch)} to ${plain(res.ref)}. On the sandbox: git merge --ff-only github/${plain(res.branch)}`);
}

module.exports = {
  activate,
  deactivate,
};

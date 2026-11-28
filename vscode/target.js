// @ts-check
'use strict';

// The parts of the extension that do not use the vscode module, so
// that node can test them.

const { spawn } = require('child_process');

/**
 * sshTarget returns the ssh host and the path of a workspace folder URI
 * of a Remote-SSH window, or null for other URIs.
 *
 * Remote-SSH puts the host in the authority: "ssh-remote+<host>". For
 * some hosts, for example a host with a user, it uses the hex form of
 * JSON: "ssh-remote+7b22686f73744e616d65223a22...7d".
 *
 * @param {{scheme: string, authority: string, path: string}} uri
 * @returns {{host: string, path: string} | null}
 */
function sshTarget(uri) {
  if (uri.scheme !== 'vscode-remote') {
    return null;
  }
  const m = /^ssh-remote\+(.+)$/.exec(uri.authority);
  if (!m) {
    return null;
  }
  let host = decodeURIComponent(m[1]);
  if (/^([0-9a-f]{2})+$/i.test(host)) {
    try {
      const j = JSON.parse(Buffer.from(host, 'hex').toString('utf8'));
      if (j && typeof j.hostName === 'string') {
        if (j.port) {
          throw new Error(`Remote-SSH host ${j.hostName} has port ${j.port}; use an ~/.ssh/config alias for it`);
        }
        host = (j.user ? j.user + '@' : '') + j.hostName;
      }
    } catch (e) {
      if (e instanceof SyntaxError) {
        // Not JSON: the host name is only hex digits.
      } else {
        throw e;
      }
    }
  }
  if (!uri.path.startsWith('/')) {
    return null;
  }
  return { host, path: uri.path };
}

/**
 * sameHost reports whether the host of a Remote-SSH window is the ssh
 * host that aix uses. A user in the window host does not count.
 *
 * @param {string} windowHost
 * @param {string} aixHost
 */
function sameHost(windowHost, aixHost) {
  const strip = (/** @type {string} */ h) => h.replace(/^.*@/, '').toLowerCase();
  return strip(windowHost) === strip(aixHost);
}

/**
 * plain returns text from the sandbox in a form that VS Code shows as
 * plain text. VS Code notifications render Markdown links such as
 * [text](command:x), and the sandbox is not trusted, so plain removes
 * the brackets of links and keeps one line of a reasonable length.
 *
 * @param {unknown} text
 * @returns {string}
 */
function plain(text) {
  let s = String(text ?? '')
    .replace(/[\u0000-\u001f\u007f]+/g, ' ')
    .replace(/[\[\]]/g, (c) => (c === '[' ? '(' : ')'));
  if (s.length > 300) {
    s = s.slice(0, 300) + '…';
  }
  return s.trim();
}

/**
 * pushDetail returns the text of the dialog that confirms a push, from
 * the plan of "aix -json push". aix got the facts with git on the
 * laptop, but the commit subjects and the file names come from the
 * sandbox, so they go through plain.
 *
 * @param {any} p
 * @returns {string}
 */
function pushDetail(p) {
  const lines = [];
  lines.push(p.old ? `This replaces ${p.branch} on GitHub (now ${plain(p.old).slice(0, 12)}).` : `${p.branch} is a new branch on GitHub.`);
  lines.push('');
  lines.push(`${p.count} commit${p.count === 1 ? '' : 's'} after ${plain(p.base)}:`);
  for (const c of p.commits || []) {
    lines.push(`${plain(c.sha)} ${plain(c.subject)}`);
  }
  if (p.count > (p.commits || []).length) {
    lines.push(`… and ${p.count - p.commits.length} more`);
  }
  const files = p.files || [];
  lines.push('');
  lines.push(`${files.length + (p.moreFiles || 0)} files:`);
  for (const f of files.slice(0, 30)) {
    lines.push(`${plain(f.status)} ${plain(f.path)}`);
  }
  if (files.length + (p.moreFiles || 0) > 30) {
    lines.push(`… and ${files.length + (p.moreFiles || 0) - 30} more`);
  }
  if (p.workflows) {
    lines.push('');
    lines.push('WARNING: the commits change files in .github/. GitHub can run the workflows of the branch with the secrets of the repo.');
  }
  lines.push('');
  lines.push('Changes that are not committed are not sent.');
  return lines.join('\n');
}

/** Cancelled tells that the user stopped the action. */
class Cancelled extends Error {}

/**
 * runAix runs "aix -json <args>" and returns its result. aix writes
 * JSON lines on stdout. If aix asks to confirm, the line has the plan
 * and a code: runAix calls confirmPlan with the line, and writes the
 * code to aix only if confirmPlan returns true. Thus aix does the
 * action only after the user confirms in VS Code, and aix stays the
 * only program that does actions.
 *
 * @param {string} program
 * @param {string[]} args
 * @param {(msg: any) => Promise<boolean>} confirmPlan
 * @param {(kill: () => void) => void} [onStart]
 * @returns {Promise<any>}
 */
function runAix(program, args, confirmPlan, onStart) {
  return new Promise((resolve, reject) => {
    const child = spawn(program, ['-json', ...args], { stdio: ['pipe', 'pipe', 'pipe'] });
    let out = '';
    let stderr = '';
    let result;
    let declined = false;
    /** @type {Promise<void>} */
    let pending = Promise.resolve();
    onStart?.(() => {
      declined = true;
      child.kill();
    });
    child.on('error', (e) => {
      /** @type {any} */
      const err = e;
      reject(err.code === 'ENOENT' ? new Error(`Cannot find ${program}. Install aix on this computer, or set aix.path.`) : e);
    });
    child.stderr.on('data', (d) => {
      if (stderr.length < 64 << 10) {
        stderr += d;
      }
    });
    child.stdout.on('data', (d) => {
      out += d;
      let i;
      while ((i = out.indexOf('\n')) >= 0) {
        const line = out.slice(0, i);
        out = out.slice(i + 1);
        let msg;
        try {
          msg = JSON.parse(line);
        } catch {
          continue;
        }
        if (msg.result !== undefined) {
          result = msg.result;
        } else if (typeof msg.code === 'string') {
          pending = pending.then(async () => {
            let ok = false;
            try {
              ok = await confirmPlan(msg);
            } catch {}
            if (!ok) {
              declined = true;
            }
            child.stdin.end(ok ? msg.code + '\n' : '\n');
          });
        }
      }
    });
    child.on('close', (code) => {
      pending.then(() => {
        if (declined) {
          reject(new Cancelled());
        } else if (code === 0) {
          resolve(result);
        } else {
          reject(new Error(stderr.trim() || `aix exited with status ${code}`));
        }
      });
    });
  });
}

module.exports = {
  Cancelled,
  plain,
  pushDetail,
  runAix,
  sameHost,
  sshTarget,
};

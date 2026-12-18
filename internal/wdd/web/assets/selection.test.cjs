const assert = require('node:assert/strict');
const {readFileSync} = require('node:fs');
const {test} = require('node:test');
const vm = require('node:vm');

// The selection of the changes is on wdd (SaveSelection). The picker
// saves the excluded changes and loads the page again.
const app = readFileSync(__dirname + '/app.js', 'utf8');
const start = app.indexOf('  // The selection of the changes is on wdd');
const end = app.indexOf('  function setupDiffMore()', start);
const script = '(function(){' + app.slice(start, end) + '})()';

function picker(url, {values = ['abc', 'def', 'working'], ok = true} = {}) {
  const choices = values.map(value => ({value, checked: true}));
  const elements = new Map();
  function element(id) {
    if (!elements.has(id)) elements.set(id, {
      hidden: true,
      addEventListener(event, fn) { this[event] = fn; },
      querySelectorAll() { return choices; },
      setAttribute() {},
      contains() { return false; },
      dataset: id === 'send-comments' ? {kind: 'worktrees', name: 'repo-feature'} : {},
    });
    return elements.get(id);
  }
  const location = {href: url};
  const requests = [];
  const alerts = [];
  vm.runInNewContext(script, {
    URL, location,
    document: {getElementById: element, body: {appendChild() {}}, addEventListener() {}},
    window: {addEventListener() {}, alert(m) { alerts.push(m); }},
    checkoutRef(kind, name) { return {kind: kind === 'worktrees' ? 'CHECKOUT_KIND_WORKTREE' : 'CHECKOUT_KIND_REPO', name}; },
    rpc(method, body) {
      requests.push({method, body});
      return ok ? Promise.resolve({}) : Promise.reject(new Error('no'));
    },
  });
  return {location, choices, requests, alerts, click(id) { element(id).click(); }};
}

async function settle() {
  await new Promise(resolve => setImmediate(resolve));
}

const url = 'http://localhost/worktrees/repo-feature/';

test('the page does not change its URL when it loads', () => {
  const view = picker(url + '?context=full');
  assert.equal(view.location.href, url + '?context=full');
  assert.equal(view.requests.length, 0);
});

test('apply saves the excluded changes, and leaves the commit view and full context', async () => {
  const view = picker(url + '?commit=abc&context=full&n=2');
  view.choices[1].checked = false;
  view.click('diff-picker-apply');
  await settle();
  assert.deepEqual(JSON.parse(JSON.stringify(view.requests)), [{
    method: 'SaveSelection',
    body: {ref: {kind: 'CHECKOUT_KIND_WORKTREE', name: 'repo-feature'}, selection: {excluded: ['def']}},
  }]);
  assert.equal(view.location.href, url + '?n=2');
});

test('none and all set the choices', async () => {
  const view = picker(url);
  view.click('diff-picker-none');
  assert.ok(view.choices.every(c => !c.checked));
  view.click('diff-picker-all');
  assert.ok(view.choices.every(c => c.checked));
  view.click('diff-picker-apply');
  await settle();
  assert.deepEqual(JSON.parse(JSON.stringify(view.requests[0].body.selection.excluded)), []);
});

test('a failed save does not load the page again', async () => {
  const view = picker(url, {ok: false});
  view.click('diff-picker-apply');
  await settle();
  assert.equal(view.location.href, url);
  assert.match(view.alerts[0], /cannot save the selection/);
});

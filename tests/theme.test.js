const output = typeof print === 'function' ? print : console.log;
const assert = (ok, message) => { if (!ok) throw new Error(message); };
function run(saved = null, blocked = false) {
  const attrs = {};
  const metaAttrs = { content: 'light dark' };
  const events = {};
  const windowEvents = {};
  let systemChange;
  let dark = true;
  const writes = [];
  const removals = [];
  const media = { get matches() { return dark; }, addEventListener(name, fn) { systemChange = fn; } };
  const toggle = { setAttribute(k, v) { attrs[k] = v; }, addEventListener(k, fn) { events[k] = fn; } };
  const colorSchemeMeta = { setAttribute(k, v) { metaAttrs[k] = v; } };
  globalThis.document = {
    documentElement: { setAttribute(k, v) { attrs[k] = v; }, getAttribute(k) { return attrs[k]; } },
    body: { dataset: { messages: JSON.stringify({ 'theme.switchToLight': 'Light', 'theme.switchToDark': 'Dark' }) } },
    querySelector(selector) {
      if (selector === 'meta[name="color-scheme"]') return colorSchemeMeta;
      if (selector === '[data-theme-toggle]') return toggle;
      return null;
    },
  };
  globalThis.localStorage = {
    getItem(key) {
      if (blocked) throw new Error('blocked');
      return key === 'mj-theme' ? saved : null;
    },
    setItem(key, value) {
      if (blocked) throw new Error('blocked');
      if (key === 'mj-theme') saved = value;
      writes.push({ k: key, v: value });
    },
    removeItem(key) {
      if (blocked) throw new Error('blocked');
      if (key === 'mj-theme') saved = null;
      removals.push(key);
    },
  };
  globalThis.window = {
    matchMedia() { return media; },
    addEventListener(name, fn) { windowEvents[name] = fn; },
  };
  function loadScript(name) {
    if (typeof require === 'function') (0, eval)(require('node:fs').readFileSync(`assets/static/js/${name}.js`, 'utf8'));
    else load(`assets/static/js/${name}.js`);
  }
  loadScript('theme-init');
  const initial = attrs['data-theme'];
  const initialMeta = metaAttrs.content;
  loadScript('theme');
  return {
    attrs,
    metaAttrs,
    initial,
    initialMeta,
    writes,
    removals,
    click() { events.click(); },
    change(value) { dark = value; if (systemChange) systemChange(media); },
    storage(event) { if (windowEvents.storage) windowEvents.storage(event); },
  };
}

let f = run();
assert(f.initial === 'dark' && f.initialMeta === 'dark' && f.attrs['data-theme'] === 'dark' && f.metaAttrs.content === 'dark', 'initial system dark theme must match bootstrap and color-scheme meta');
assert(f.writes.length === 0, 'system detection must not persist an explicit preference');
f.change(false);
assert(f.attrs['data-theme'] === 'light' && f.metaAttrs.content === 'light' && f.attrs['aria-label'] === 'Dark', 'unselected theme follows device changes with accessible label and color-scheme meta');
f.click();
assert(f.writes.length === 1 && f.writes[0].k === 'mj-theme' && f.writes[0].v === 'dark' && f.attrs['aria-pressed'] === 'true' && f.metaAttrs.content === 'dark', 'toggle persists explicit choice when diverging from system');
f.change(false);
assert(f.attrs['data-theme'] === 'dark' && f.metaAttrs.content === 'dark', 'device changes cannot override explicit choice');
f.click();
assert(f.attrs['data-theme'] === 'light' && f.metaAttrs.content === 'light' && f.removals.length === 1 && f.removals[0] === 'mj-theme', 'toggling back to match system removes saved preference');
f.change(true);
assert(f.attrs['data-theme'] === 'dark' && f.metaAttrs.content === 'dark', 'reverting to system resumes following device changes');

f.storage({ key: 'unrelated', newValue: 'light' });
assert(f.attrs['data-theme'] === 'dark', 'storage events for unrelated keys are ignored');
localStorage.setItem('mj-theme', 'light');
f.storage({ key: 'mj-theme', newValue: 'light' });
assert(f.attrs['data-theme'] === 'light' && f.metaAttrs.content === 'light', 'storage event updates theme to explicit tab change');
f.change(false);
f.change(true);
assert(f.attrs['data-theme'] === 'light', 'explicit theme from storage event stays fixed across device changes');
localStorage.removeItem('mj-theme');
f.storage({ key: 'mj-theme', newValue: null });
assert(f.attrs['data-theme'] === 'dark' && f.metaAttrs.content === 'dark', 'storage removal reverts theme to system preference');
localStorage.setItem('mj-theme', 'light');
f.storage({ key: 'mj-theme', newValue: 'light' });
localStorage.removeItem('mj-theme');
f.storage({ key: null, newValue: null });
assert(f.attrs['data-theme'] === 'dark' && f.metaAttrs.content === 'dark', 'storage clear reverts theme to system preference');

f.change(false);
f.click();
assert(
  f.attrs['data-theme'] === 'dark' && localStorage.getItem('mj-theme') === 'dark',
  'local toggle saves dark preference while system is light',
);
f.storage({ key: 'mj-theme', newValue: null });
assert(
  f.attrs['data-theme'] === 'dark' && f.metaAttrs.content === 'dark',
  'stale storage removal payload does not overwrite newer saved theme',
);
f.change(true);
f.change(false);
assert(f.attrs['data-theme'] === 'dark', 'newer saved theme remains explicit after stale storage event');

f = run('light');
assert(f.initial === 'light' && f.initialMeta === 'light' && f.attrs['data-theme'] === 'light', 'saved light overrides dark device');
f.change(true);
assert(f.attrs['data-theme'] === 'light', 'saved preference stays fixed');
f = run('invalid');
assert(f.initial === 'dark' && f.attrs['data-theme'] === 'dark', 'invalid storage values fall back to device');
f = run(null, true);
assert(f.initial === 'dark', 'blocked storage must still apply device theme before CSS');
f.change(false);
assert(f.attrs['data-theme'] === 'light', 'blocked storage must not prevent device following');
f.click();
f.change(false);
assert(f.attrs['data-theme'] === 'dark', 'manual choice remains effective in memory when storage is blocked');
output('PASS theme browser regressions');

import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import { i18nSandbox } from './i18n-sandbox.mjs';

// A new device arrives with its bootstrap work already queued: devices.on_enroll
// makes the enrollment handshake create one pre-approved job per on-enrollment
// task that reaches the device (attached directly, or through a policy that
// targets its OS). The console offers the switch only to a server that has it,
// and the task editor offers the kind with a plain explanation.

const settings = await readFile(new URL('../src/screens-rmm2.jsx', import.meta.url), 'utf8');
const tasks = await readFile(new URL('../src/screens-rmm.jsx', import.meta.url), 'utf8');

test('the settings offer the switch only to a server that has it, and send it', () => {
  assert.match(settings, /on_enroll: !!c\.devices\?\.on_enroll/, 'an older server reads as off');
  assert.match(settings, /devices: \{ macos_name: form\.macos_name, on_enroll: form\.on_enroll \}/, 'sent only to a server that knows it');
  assert.match(settings, /<Field label=\{t\('cfg\.onEnrollTasks'\)\} hint=\{t\('cfg\.onEnrollTasksHint'\)\}>/, 'the switch sits in the Devices card');
  assert.match(settings, /value=\{form\.on_enroll \? 'on' : 'off'\}/, 'it is an on/off switch like the others');
});

test('the task editor offers the kind and sends no cadence with it', () => {
  assert.match(tasks, /\['interval', 'daily', 'weekly', 'on_enroll', 'on_check_failure'\]/, 'the kind buttons include on enrollment');
  assert.match(tasks, /kind === 'on_enroll' && <div className="text-\[12\.5px\] text-muted">\{t\('tasks\.onEnrollHint'\)\}<\/div>/, 'it explains itself');
  assert.match(tasks, /interval_sec: onFailure \|\| onEnroll \? 0 : Number\(intervalSec\)/, 'no interval is sent for the kind');
});

test('every console language names the option and the kind', async () => {
  const sb = await i18nSandbox();
  for (const [locale, s] of Object.entries(sb.window.LOCALE_STRINGS)) {
    for (const key of ['cfg.onEnrollTasks', 'cfg.onEnrollTasksHint', 'tasks.kind.on_enroll', 'tasks.onEnrollHint']) {
      assert.ok(s[key] && s[key].trim(), locale + ': ' + key);
    }
  }
});

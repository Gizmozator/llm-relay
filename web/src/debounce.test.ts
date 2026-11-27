// Node's built-in test runner over the debounce helper (see debounce.ts).
// Mock timers keep the run instant; ticket #41 (audit-log filter debounce).
import test, { mock } from 'node:test';
import assert from 'node:assert/strict';
import { debounce } from './debounce.ts';

test('debounce fires once per quiet period, with the latest arguments', () => {
  mock.timers.enable({ apis: ['setTimeout'] });
  try {
    const calls: string[] = [];
    const d = debounce((v: string) => calls.push(v), 300);
    d('a');
    d('ab');
    d('abc');
    mock.timers.tick(299);
    assert.deepEqual(calls, [], 'must not fire before the window elapses');
    mock.timers.tick(1);
    assert.deepEqual(calls, ['abc'], 'fires once, with the last value');
    d('x');
    mock.timers.tick(300);
    assert.deepEqual(calls, ['abc', 'x'], 'a later burst gets its own firing');
  } finally {
    mock.timers.reset();
  }
});

test('each call restarts the window (trailing edge)', () => {
  mock.timers.enable({ apis: ['setTimeout'] });
  try {
    let n = 0;
    const d = debounce(() => n++, 300);
    for (let i = 0; i < 10; i++) {
      d();
      mock.timers.tick(100); // keystrokes faster than the window
    }
    assert.equal(n, 0, 'continuous typing never fires');
    mock.timers.tick(300);
    assert.equal(n, 1, 'exactly one firing after the pause');
  } finally {
    mock.timers.reset();
  }
});

test('cancel drops the pending invocation', () => {
  mock.timers.enable({ apis: ['setTimeout'] });
  try {
    let n = 0;
    const d = debounce(() => n++, 300);
    d();
    d.cancel();
    mock.timers.tick(1000);
    assert.equal(n, 0, 'nothing fires after cancel');
    d(); // usable again after a cancel
    mock.timers.tick(300);
    assert.equal(n, 1);
  } finally {
    mock.timers.reset();
  }
});

// A browser small enough to run chat.js under `node --test`, against a
// scripted server. Test support only; it is not embedded in the binary.

const realSetTimeout = globalThis.setTimeout;
export const tick = (ms = 0) => new Promise((r) => realSetTimeout(r, ms));

// hubRequests: every request any page made to the hub's chat API or its event
// stream. The page uses only /lever/api; a suite asserts this stays empty.
export const hubRequests = [];
const noteHub = (method, path) => {
  if (/^\/(?:api\/v1|events)(?:[/?]|$)/.test(String(path))) hubRequests.push(`${method} ${path}`);
};

class FakeNode {
  constructor(tag) {
    Object.assign(this, { tag, children: [], hidden: false, disabled: false, className: '', style: { setProperty(k, v) { this[k] = v; }, removeProperty(k) { delete this[k]; } }, listeners: {}, text: '', value: '', attrs: {} });
    Object.assign(this, { scrollHeight: 0, scrollTop: 0, clientHeight: 0 });
    const classes = new Set();
    this.classList = { add: (c) => classes.add(c), remove: (c) => classes.delete(c), contains: (c) => classes.has(c), toggle: (c, on) => (on ? classes.add(c) : classes.delete(c)) };
  }
  set textContent(v) {
    this.text = String(v);
    this.children = [];
  }
  get textContent() {
    return this.text + this.children.map((c) => c.textContent).join('');
  }
  append(...nodes) {
    for (const n of nodes) {
      const add = n.tag === '#fragment' ? n.children : [n];
      for (const c of add) {
        if (c.parentNode && c.parentNode !== this) c.parentNode.children = c.parentNode.children.filter((x) => x !== c);
        c.parentNode = this;
      }
      this.children.push(...add);
    }
  }
  remove() {
    if (this.parentNode) this.parentNode.children = this.parentNode.children.filter((x) => x !== this);
    this.parentNode = null;
  }
  replaceChildren(...nodes) {
    for (const c of this.children) if (!nodes.includes(c)) c.parentNode = null;
    this.children = [];
    this.append(...nodes);
  }
  replaceWith(n) {
    n.parentNode = this.parentNode;
    this.parentNode.children = this.parentNode.children.map((x) => (x === this ? n : x));
    this.parentNode = null;
  }
  cloneNode() {
    return new FakeNode(this.tag);
  }
  addEventListener(type, f) {
    (this.listeners[type] ||= []).push(f);
  }
  dispatch(type, ev = {}) {
    for (const f of this.listeners[type] || []) f({ preventDefault() {}, ...ev });
  }
  setAttribute(k, v) {
    this.attrs[k] = String(v);
  }
  removeAttribute(k) {
    delete this.attrs[k];
  }
  focus() {
    FakeNode.focused = this;
  }
  contains(n) {
    return n === this || this.children.some((c) => c.contains(n));
  }
  // In the document: under one of the page's own nodes (chat.html's, by id,
  // and the body). A node removed, or built and never placed, is not.
  get isConnected() {
    for (let n = this; n; n = n.parentNode) if (n.root) return true;
    return false;
  }
  setSelectionRange(a, b) {
    this.selectionStart = a;
    this.selectionEnd = b;
  }
  click() {
    this.clicks = (this.clicks || 0) + 1;
  }
  getAttribute(k) {
    return Object.hasOwn(this.attrs, k) ? this.attrs[k] : null;
  }
  // closest: only the one attribute selector the page uses.
  closest(sel) {
    const m = /^\[([\w-]+)\]$/.exec(sel);
    if (!m) throw new Error(`fakebrowser: closest(${sel}) is not supported`);
    for (let n = this; n; n = n.parentNode) if (n.attrs && Object.hasOwn(n.attrs, m[1])) return n;
    return null;
  }
  // A <dialog>: open while shown modal; close fires close once.
  showModal() {
    this.open = true;
  }
  close() {
    if (!this.open) return;
    this.open = false;
    this.dispatch('close');
  }
}

// sseStream is a live stream the scripted server answers with ({status:
// 200, stream}): the test pushes text, ends it or breaks it; reads counts
// the readers, and aborted says the page let it go.
export function sseStream() {
  const queue = [];
  let wake = null;
  const s = {
    readers: 0,
    aborted: false,
    push(text) {
      queue.push({ value: new TextEncoder().encode(text) });
      if (wake) wake();
    },
    end() {
      queue.push({ done: true });
      if (wake) wake();
    },
    fail() {
      queue.push({ error: true });
      if (wake) wake();
    },
    reader(signal) {
      s.readers++;
      signal?.addEventListener('abort', () => {
        s.aborted = true;
        if (wake) wake();
      });
      return {
        read: async () => {
          for (;;) {
            if (s.aborted) throw new Error('aborted');
            if (queue.length) {
              const q = queue.shift();
              if (q.error) throw new Error('network');
              return q.done ? { done: true, value: undefined } : { done: false, value: q.value };
            }
            await new Promise((r) => (wake = r));
            wake = null;
          }
        },
      };
    },
  };
  return s;
}

// hub is the scripted server: (method, path, body) → {status, body}, or
// {down: true} for a network fault.
let loads = 0;
export async function load(hub, opts = {}) {
  const env = { els: {}, calls: [], streams: [], intervals: [], timers: [], reloads: 0, store: { 'lever-chat-format': '2', ...opts.store }, log: [], pointerFine: true, progress: [] };
  const doc = new FakeNode('#document');
  doc.getElementById = (id) => (env.els[id] ||= Object.assign(new FakeNode(id), { root: true }));
  doc.createElement = (tag) => new FakeNode(tag);
  doc.createDocumentFragment = () => new FakeNode('#fragment');
  doc.createTextNode = (t) => Object.assign(new FakeNode('#text'), { text: String(t) });
  // The page's "lever:room" and "lever:agents" events, by detail; each goes
  // to the document's listeners too (the page's other scripts).
  env.roomEvents = [];
  doc.dispatchEvent = (ev) => {
    env.roomEvents.push({ type: ev.type, detail: ev.detail });
    let kept = true;
    doc.dispatch(ev.type, { detail: ev.detail, preventDefault: () => { kept = false; } });
    return kept;
  };
  doc.visibilityState = 'visible';
  doc.title = '';
  doc.body = Object.assign(new FakeNode('body'), { root: true });
  // The state chat.html starts in.
  for (const id of ['older', 'error', 'retry', 'discard', 'composer', 'ask', 'listnote', 'note', 'label', 'readonly', 'push', 'pushnote', 'attach', 'files', 'filespanel', 'filesnote', 'upload', 'pending',
    'readvoicerow', 'settings', 'settingspanel', 'more', 'autosendrow', 'autoreadrow', 'readhint', 'others', 'others-title', 'rooms-title', 'direct-title', 'newmenu', 'avatar', 'about', 'showme', 'tabs', 'termaway', 'termaway-open', 'showmembers', 'membernote', 'contactnote', 'chathost', 'memberline', 'roomnote', 'roombar',
    'contactmark', 'composemark', 'complete', 'hiddennote', 'contactroom', 'live', 'liveterm', 'livenote', 'livemsg', 'infonote', 'infomsg', 'infoterm',
    ...['live', 'info'].flatMap((w) => ['start', 'suspend', 'restart', 'stop', 'new-conversation'].map((v) => `${w}-${v}`))]) doc.getElementById(id).hidden = true;
  // The download sign the page copies.
  doc.getElementById('fileget').append(new FakeNode('svg'));
  // fieldsEnabled: what a browser that restores form state over a reload leaves.
  for (const id of ['text', 'send']) doc.getElementById(id).disabled = !opts.fieldsEnabled;
  globalThis.document = doc;
  // The page's click handlers ask e.target instanceof Element.
  globalThis.Element = FakeNode;
  env.document = doc;
  const winListeners = {};
  // confirm answers from env.confirmAnswers in turn (true once they run out)
  // and records each question in env.confirms.
  env.confirms = [];
  env.confirmAnswers = [];
  globalThis.window = {
    innerWidth: 1400,
    // opts.narrow: a phone's width (a min-width query does not match).
    matchMedia: (q) => ({ matches: opts.narrow && /min-width/.test(String(q)) ? false : env.pointerFine }),
    addEventListener: (t, f) => (winListeners[t] ||= []).push(f),
    confirm: (q) => {
      env.confirms.push(q);
      return env.confirmAnswers.length ? env.confirmAnswers.shift() : true;
    },
  };
  // Layout (opts.layout): a ResizeObserver whose callback a test runs
  // (env.relayout), a visual viewport a test moves (env.moveViewport), and a
  // log box (#scroll) that clamps its scrollTop as a browser does. Without
  // it the page has neither, as an old browser.
  delete globalThis.ResizeObserver;
  const rootProps = {};
  doc.documentElement = { style: { setProperty: (k, v) => (rootProps[k] = v), removeProperty: (k) => delete rootProps[k] } };
  env.rootProps = rootProps;
  if (opts.layout) {
    env.observed = [];
    globalThis.ResizeObserver = class {
      constructor(f) {
        env.relayout = () => f([]);
      }
      observe(n) {
        env.observed.push(n.tag);
      }
    };
    const vvl = {};
    env.viewport = { width: 390, height: 800, offsetTop: 0, scale: 1, addEventListener: (t, f) => (vvl[t] ||= []).push(f) };
    env.moveViewport = (o) => {
      Object.assign(env.viewport, o);
      for (const f of [...(vvl.resize || []), ...(vvl.scroll || [])]) f({});
    };
    // A rotation reported to the window only.
    env.rotate = (o) => {
      Object.assign(env.viewport, o);
      for (const f of winListeners.resize || []) f({});
    };
    globalThis.window.visualViewport = env.viewport;
    globalThis.window.innerHeight = 800;
    const box = doc.getElementById('scroll');
    let top = 0;
    Object.defineProperty(box, 'scrollTop', {
      get: () => top,
      set: (v) => (top = Math.max(0, Math.min(v, box.scrollHeight - box.clientHeight))),
    });
    Object.assign(box, { scrollHeight: 1000, clientHeight: 600 });
    // The person scrolls the log to y.
    env.scrollTo = (y) => {
      box.scrollTop = y;
      box.dispatch('scroll');
    };
  }
  // pagehide is the page being closed, navigated away from or frozen.
  env.hide = async () => {
    doc.visibilityState = 'hidden';
    doc.hidden = true;
    doc.dispatch('visibilitychange');
    await tick(5);
  };
  env.show = async () => {
    doc.visibilityState = 'visible';
    doc.hidden = false;
    doc.dispatch('visibilitychange');
    await tick(5);
  };
  // online is the network coming back.
  env.online = async () => {
    for (const f of winListeners.online || []) f({});
    await tick(5);
  };
  env.pagehide = async () => {
    for (const f of winListeners.pagehide || []) f({ persisted: false });
    await tick(5);
  };
  // Trusted Types as the push-on CSP sets it (opts.trustedTypes): only the
  // policy name lever-sw, once; a script-URL sink refuses a plain string.
  if (opts.trustedTypes) {
    env.tt = { policies: {}, refused: 0 };
    globalThis.window.trustedTypes = {
      createPolicy: (name, rules) => {
        if (name !== 'lever-sw' || env.tt.policies[name]) {
          env.tt.refused++;
          throw new TypeError(`policy ${name} refused by the CSP`);
        }
        const p = { name, createScriptURL: (u) => ({ trusted: 'TrustedScriptURL', url: rules.createScriptURL(u) }) };
        env.tt.policies[name] = p;
        return p;
      },
    };
  }
  globalThis.location = { origin: 'https://mac.ts.net', pathname: opts.path || '/lever/chat', reload: () => env.reloads++ };
  // Push: present only when a test asks (opts.push), as in a browser
  // without it (iOS outside a Home Screen app).
  env.replaced = [];
  globalThis.history = { replaceState: (...a) => env.replaced.push(a) };
  globalThis.location.hash = opts.hash || '';
  let swListeners = {};
  env.swMessage = (data) => (swListeners.message || []).forEach((f) => f({ data }));
  if (opts.push) {
    const p = (env.push = { permission: opts.push.permission || 'default', registerCalls: [], subscribeOpts: null, sub: null, registered: null });
    const fakeSub = () => ({
      endpoint: 'https://fcm.googleapis.com/fcm/send/fake',
      toJSON: () => ({ endpoint: 'https://fcm.googleapis.com/fcm/send/fake', expirationTime: null, keys: { p256dh: 'P', auth: 'A' } }),
      unsubscribe: async () => { p.sub = null; return true; },
    });
    const reg = {
      pushManager: {
        getSubscription: async () => p.sub,
        subscribe: async (o) => { if (opts.push.subscribeFails) throw new Error('no'); p.subscribeOpts = o; p.sub = fakeSub(); return p.sub; },
      },
      unregister: async () => { p.registered = null; return true; },
    };
    if (opts.push.registered) p.registered = reg;
    if (opts.push.existing) p.sub = fakeSub();
    globalThis.window.PushManager = class {};
    globalThis.Notification = { get permission() { return p.permission; }, requestPermission: async () => (p.permission = opts.push.grant || 'granted') };
    Object.defineProperty(globalThis, 'navigator', { configurable: true, writable: true, value: { serviceWorker: {
      register: async (url, o) => {
        // As Chrome does under require-trusted-types-for 'script'.
        if (globalThis.window.trustedTypes && typeof url === 'string') throw new TypeError("This document requires 'TrustedScriptURL' assignment.");
        const trusted = typeof url === 'object';
        p.registerCalls.push(trusted ? { url: url.url, scope: o && o.scope, trusted } : { url, scope: o && o.scope });
        p.registered = reg;
        return reg;
      },
      get ready() { return Promise.resolve(reg); },
      getRegistration: async () => p.registered || undefined,
      addEventListener: (t, f) => (swListeners[t] ||= []).push(f),
    } } });
  } else {
    delete globalThis.Notification;
    Object.defineProperty(globalThis, 'navigator', { configurable: true, writable: true, value: {} });
  }
  // Dictation (opts.media): decoding gives opts.media.decoded (default 1 s at
  // 48 kHz) or throws with opts.media.decodeFails.
  if (opts.media) {
    const m = (env.media = { streams: 0, stopped: 0, recorders: [], renders: [], denied: !!opts.media.denied });
    globalThis.navigator.mediaDevices = {
      getUserMedia: async (c) => {
        m.constraints = c;
        if (m.denied) throw new Error('NotAllowedError');
        m.streams++;
        return { getTracks: () => [{ stop: () => m.stopped++ }] };
      },
    };
    globalThis.window.MediaRecorder = class {
      constructor(stream) {
        Object.assign(this, { stream, state: 'inactive', mimeType: 'audio/webm', listeners: {} });
        m.recorders.push(this);
      }
      addEventListener(t, f) {
        (this.listeners[t] ||= []).push(f);
      }
      start(slice) {
        this.slice = slice;
        this.state = 'recording';
      }
      stop() {
        this.state = 'inactive';
        for (const f of this.listeners.dataavailable || []) f({ data: new Blob([new Uint8Array(100)]) });
        for (const f of this.listeners.stop || []) f({});
      }
    };
    globalThis.window.OfflineAudioContext = class {
      constructor(channels, length, rate) {
        Object.assign(this, { channels, length, rate, destination: { kind: 'destination' } });
      }
      async decodeAudioData(buf) {
        m.decodedBytes = buf.byteLength;
        if (opts.media.decodeFails) throw new Error('EncodingError');
        const d = opts.media.decoded || { length: 48000, sampleRate: 48000 };
        return { ...d, numberOfChannels: 1 };
      }
      createBufferSource() {
        const ctx = this;
        return { connect(dest) { this.dest = dest; }, start() { ctx.started = true; } };
      }
      async startRendering() {
        m.renders.push({ channels: this.channels, length: this.length, rate: this.rate });
        const data = new Float32Array(this.length).map((_, i) => (i % 2 ? 0.5 : -0.5));
        return { getChannelData: () => data };
      }
    };
  } else {
    delete globalThis.window.MediaRecorder;
  }
  if (opts.speech) {
    const sp = (env.speech = { spoken: [], cancels: 0, listeners: {} });
    globalThis.window.SpeechSynthesisUtterance = class {
      constructor(text) {
        Object.assign(this, { text, listeners: {} });
      }
      addEventListener(t, f) {
        (this.listeners[t] ||= []).push(f);
      }
    };
    globalThis.window.speechSynthesis = {
      getVoices: () => opts.speech.voices || [],
      speak: (u) => sp.spoken.push(u),
      cancel: () => sp.cancels++,
      addEventListener: (t, f) => (sp.listeners[t] ||= []).push(f),
    };
    env.endSpeech = () => {
      const u = sp.spoken[sp.spoken.length - 1];
      for (const f of u.listeners.end || []) f({});
    };
  }
  // env.endAudio() ends the part playing.
  if (opts.audio) {
    const au = (env.audio = { contexts: 0, resumes: 0, decoded: [], played: [], stopped: 0 });
    globalThis.window.AudioContext = class {
      constructor() {
        au.contexts++;
        this.destination = { kind: 'destination' };
      }
      async resume() {
        au.resumes++;
      }
      async decodeAudioData(buf) {
        const text = new TextDecoder().decode(new Uint8Array(buf));
        if (opts.audio.decodeFails || text === 'not audio') throw new Error('EncodingError');
        au.decoded.push(text);
        return { text };
      }
      createBufferSource() {
        const src = {
          listeners: {},
          connect(dest) {
            this.dest = dest;
          },
          addEventListener(t, f) {
            (this.listeners[t] ||= []).push(f);
          },
          start() {
            au.played.push(this.buffer.text);
            au.current = this;
          },
          stop() {
            au.stopped++;
            this.end();
          },
          end() {
            if (this.ended) return;
            this.ended = true;
            for (const f of this.listeners.ended || []) f({});
          },
        };
        return src;
      }
    };
    globalThis.navigator.audioSession = { type: 'auto' };
    env.endAudio = async () => {
      au.current.end();
      await tick(5);
    };
  } else {
    delete globalThis.window.AudioContext;
    delete globalThis.navigator.audioSession;
  }
  // The browser's sticky activation (opts.activation): absent unless a test
  // asks, as in a browser without navigator.userActivation.
  if (opts.activation) globalThis.navigator.userActivation = opts.activation;
  env.act = async (type = 'pointerdown') => {
    doc.dispatch(type);
    await tick(5);
  };
  env.local = { ...opts.local };
  // opts.localThrows: storage off, as in a private window that refuses it.
  const local = (f) => (...a) => {
    if (opts.localThrows) throw new Error('SecurityError');
    return f(...a);
  };
  globalThis.localStorage = { getItem: local((k) => env.local[k] ?? null), setItem: local((k, v) => (env.local[k] = String(v))), removeItem: local((k) => delete env.local[k]) };
  FakeNode.focused = null;
  Object.defineProperty(doc, 'activeElement', { configurable: true, get: () => FakeNode.focused, set: (n) => (FakeNode.focused = n) });
  env.focused = () => FakeNode.focused;
  globalThis.sessionStorage = { getItem: (k) => env.store[k] ?? null, setItem: (k, v) => (env.store[k] = String(v)), removeItem: (k) => delete env.store[k],
    get length() { return Object.keys(env.store).length; }, key: (i) => Object.keys(env.store)[i] ?? null };
  globalThis.EventSource = class {
    static CLOSED = 2;
    constructor(url) {
      noteHub('STREAM', url);
      Object.assign(this, { url, readyState: 1, listeners: {} });
      env.streams.push(this);
      env.log.push('stream');
    }
    addEventListener(type, f) {
      (this.listeners[type] ||= []).push(f);
    }
    emit(type, ev = {}) {
      for (const f of this.listeners[type] || []) f(ev);
    }
    close() {
      this.readyState = 2;
    }
  };
  globalThis.fetch = async (path, init = {}) => {
    const method = init.method || 'GET';
    // A string body is JSON; any other (a clip) is passed on as it is.
    const body = typeof init.body === 'string' ? JSON.parse(init.body) : init.body;
    noteHub(method, path);
    env.calls.push({ method, path, body, headers: init.headers });
    env.log.push(`${method} ${path}`);
    // As a browser does: an aborted request rejects, however far it got.
    const aborted = new Promise((_, reject) => init.signal?.addEventListener('abort', () => reject(new Error('aborted'))));
    const r = await Promise.race([hub(method, path, body), aborted]);
    if (r.down) throw new Error('network');
    if (r.redirect) {
      // As a browser does: an unfollowed redirect is opaque, a followed one
      // ends in whatever the target serves (here the hub's login page, 200).
      if (init.redirect === 'manual') return { ok: false, status: 0, type: 'opaqueredirect', text: async () => '' };
      if (init.redirect === 'error') throw new Error('redirect');
      return { ok: true, status: 200, type: 'basic', text: async () => '<!doctype html><title>Sign in</title>' };
    }
    // r.stream: a live stream (sseStream), read as a browser's body reader.
    if (r.stream) {
      return {
        ok: r.status >= 200 && r.status < 300,
        status: r.status,
        type: 'basic',
        headers: { get: (k) => (k.toLowerCase() === 'content-type' ? 'text/event-stream' : null) },
        body: { getReader: () => r.stream.reader(init.signal) },
        text: async () => '',
      };
    }
    // r.audio: an audio answer (read-aloud), its bytes the given text.
    const text = r.audio !== undefined ? r.audio : typeof r.body === 'string' ? r.body : JSON.stringify(r.body);
    const type = r.audio !== undefined ? 'audio/wav' : typeof r.body === 'string' ? 'text/plain' : 'application/json';
    return {
      ok: r.status >= 200 && r.status < 300,
      status: r.status,
      headers: { get: (k) => (k.toLowerCase() === 'content-type' ? type : (r.headers || {})[k] ?? null) },
      text: async () => text,
      arrayBuffer: async () => new TextEncoder().encode(text).buffer,
    };
  };
  // Files: the hub's answer may carry progress percentages; the value of the
  // first waiting file's bar after each lands in env.progress.
  globalThis.FormData = class {
    constructor() {
      this.entries = [];
    }
    append(k, v, n) {
      this.entries.push([k, v, n]);
    }
  };
  globalThis.XMLHttpRequest = class {
    constructor() {
      this.listeners = {};
      this.upload = { listeners: {}, addEventListener(t, f) { (this.listeners[t] ||= []).push(f); } };
      this.headers = {};
    }
    open(method, path) {
      noteHub(method, path);
      Object.assign(this, { method, path });
    }
    setRequestHeader(k, v) {
      this.headers[k] = v;
    }
    addEventListener(t, f) {
      (this.listeners[t] ||= []).push(f);
    }
    emit(t) {
      for (const f of this.listeners[t] || []) f({});
    }
    abort() {
      this.gone = true;
      this.emit('abort');
    }
    async send(form) {
      const body = { form: form.entries.map(([field, v, name]) => ({ field, name, size: v.size })) };
      env.calls.push({ method: this.method, path: this.path, body, headers: this.headers });
      env.log.push(`${this.method} ${this.path}`);
      const r = await hub(this.method, this.path, body);
      for (const p of r.progress || []) {
        for (const f of this.upload.listeners.progress || []) f({ lengthComputable: true, loaded: p, total: 100 });
        env.progress.push(env.bar());
      }
      if (this.gone) return undefined;
      if (r.down) return this.emit('error');
      this.status = r.status;
      this.responseText = typeof r.body === 'string' ? r.body : JSON.stringify(r.body);
      this.emit('load');
    }
  };
  env.pick = async (...files) => {
    env.els.file.files = files;
    env.els.file.dispatch('change');
    await tick(5);
  };
  const find = (n, ok) => (ok(n) ? n : n.children.map((c) => find(c, ok)).find(Boolean));
  env.find = (n, className) => find(n, (x) => x.className.split(' ').includes(className));
  env.bar = () => find(env.els.pending, (n) => n.tag === 'progress')?.value;
  // waiting: each file in the message box, "class: text"; its remove button is
  // the last child.
  env.waiting = () => env.els.pending.children.map((li) => `${li.className}: ${li.children[0].children.filter((c) => c.className !== 'fic').map((c) => c.children.map((x) => x.textContent).join(' | ') || c.textContent).join(' ').trim()}`);
  env.unattach = (i) => env.els.pending.children[i].children[1].dispatch('click');
  let intervalIds = 0;
  globalThis.setInterval = (f, ms) => {
    env.intervals.push({ f, ms, id: ++intervalIds });
    return intervalIds;
  };
  globalThis.clearInterval = (id) => {
    env.intervals = env.intervals.filter((i) => i.id !== id);
  };
  // Timers are held, not run. runTimers fires the short ones (the page's own
  // pacing); a request's time limit runs only with runTimers(Infinity).
  let timerIds = 0;
  globalThis.setTimeout = (f, ms) => {
    env.timers.push({ f, ms, id: ++timerIds });
    return timerIds;
  };
  globalThis.clearTimeout = (id) => {
    env.timers = env.timers.filter((t) => t.id !== id);
  };
  env.runTimers = async (upTo = 10000) => {
    const due = env.timers.filter((t) => t.ms <= upTo);
    env.timers = env.timers.filter((t) => t.ms > upTo);
    for (const t of due) t.f();
    await tick(5);
  };
  env.poll = async () => {
    for (const i of env.intervals) i.f();
    await tick(5);
    await env.runTimers();
  };
  // rows leaves out the writer's colour, a class after the others.
  env.rows = () => env.els.list.children.map((r) => `${r.className.replace(/ c[0-5p]$/, '')}: ${r.children.map((c) => c.textContent).join(' / ')}`);
  // roomRows: each row of a list (rooms, direct or others; the login's own
  // two in turn when none is named) as "title | badge | preview | [state]",
  // the state its agent's dot. The screen reader's words (.sr) are left out;
  // srText reads them alone.
  const seen = (n) => (n.className === 'sr' ? '' : n.text + n.children.map(seen).join(''));
  const byClass = (n, c) => n.children.find((x) => x.className.split(' ')[0] === c);
  env.srText = (n) => (n.className === 'sr' ? n.textContent : n.children.map(env.srText).join(''));
  const dot = (n) => (byClass(n, 'avatar').children[0] ? `[${byClass(n, 'avatar').children[0].className.replace('mdot st-', '')}]` : '');
  const inLists = (list) => (list ? [list] : ['rooms', 'direct']).flatMap((l) => env.els[l].children);
  const titleOf = (li) => byClass(byClass(li.children[0], 'rhead'), 'title').textContent;
  env.roomRows = (list) => inLists(list).map((li) => {
    const b = li.children[0];
    return [titleOf(li), seen(byClass(b, 'badge')), byClass(b, 'preview').textContent, dot(b)].join(' | ').trimEnd();
  });
  env.roomRow = (title, list) => inLists(list).find((li) => titleOf(li).startsWith(title));
  // clickRoom opens the row whose title starts with title.
  env.clickRoom = async (title, list) => {
    const li = env.roomRow(title, list);
    if (!li) throw new Error(`no room row ${title}`);
    li.children[0].dispatch('click');
    await tick(5);
  };
  // memberRows: the members panel, a group's heading as "== title", a member
  // as "name | state".
  env.memberRows = () => env.els.members.children.map((li) => (li.className === 'mgroup' ? `== ${li.children[0].textContent}`
    : [byClass(li.children[0], 'mname').textContent, byClass(li.children[0], 'mstate').textContent].join(' | ').replace(/ \| $/, '')));
  // openMember shows what can be done with a member and gives those controls.
  env.member = (name) => env.els.members.children.find((li) => li.className === 'member' && byClass(li.children[0], 'mname').textContent === name);
  env.openMember = async (name) => {
    if (env.member(name).children.length === 1) env.member(name).children[0].dispatch('click');
    await tick(5);
    return env.member(name).children[1] ? env.member(name).children[1].children : [];
  };
  env.count = (method, prefix) => env.calls.filter((c) => c.method === method && c.path.startsWith(prefix)).length;
  const n = ++loads;
  // opts.scripts: the page's other scripts. A browser runs them after
  // chat.js, whose first events wait for its first answers; here they load
  // first, so they hear those events however fast the scripted server is.
  for (const f of opts.scripts || []) await import(`./${f}?load=${n}`);
  await import(`./chat.js?load=${n}`);
  // opts.panel: the operator's agent tools too, as chat.html loads them.
  if (opts.panel) await import(`./agentpanel.js?load=${n}`);
  await tick(5);
  return env;
}

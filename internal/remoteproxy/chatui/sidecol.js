// The width of the column on the right of a chat on a wide screen: the live
// output (agentpanel.js) or the agent's terminal (chat.js). It is the
// reader's to set: a grip on its left edge drags it, the arrow keys move it,
// and the choice lasts on the device, one for both. It keeps at least
// LIVE_CHAT_MIN px for the chat and never goes under LIVE_W_MIN, so a
// narrower window shrinks it to fit and a wider one gets the saved width back.
export const LIVE_W_KEY = 'lever.livewidth';
export const LIVE_W_MIN = 320;
export const LIVE_W_DEFAULT = 448; // 28rem, the width before it could be set
export const LIVE_CHAT_MIN = 420;
export const LIVE_W_STEP = 24;

// clampLiveWidth is w kept between LIVE_W_MIN and what leaves the chat its
// share of a viewport vw px wide; a non-number is the default.
export function clampLiveWidth(w, vw) {
  const n = Number(w);
  const max = Math.max(LIVE_W_MIN, Math.floor(Number(vw) || 0) - LIVE_CHAT_MIN);
  const v = Number.isFinite(n) && n > 0 ? Math.round(n) : LIVE_W_DEFAULT;
  return Math.min(Math.max(v, LIVE_W_MIN), max);
}

// savedLiveWidth reads the stored width, 0 when none (or no storage).
export function savedLiveWidth(storage) {
  try {
    const n = Number(storage.getItem(LIVE_W_KEY));
    return Number.isFinite(n) && n > 0 ? n : 0;
  } catch {
    return 0;
  }
}

export function saveLiveWidth(storage, w) {
  try {
    storage.setItem(LIVE_W_KEY, String(Math.round(w)));
  } catch {
    // no storage: the width lasts until the page is closed
  }
}

// columnWidth sets --livew on column, and lets grip change it. sizing() is
// true during a drag (the column has the class sizing then).
export function columnWidth(column, grip) {
  let mine = 0; // this page's choice, where there is no storage
  let from = null;
  const store = () => {
    try {
      return typeof localStorage === 'undefined' ? null : localStorage;
    } catch {
      return null; // storage blocked: reading the global throws
    }
  };
  // The width the chat and the column share: the chat pane's, which is the
  // window less the room list on a wide screen.
  const avail = () => (column.parentElement && column.parentElement.clientWidth) || window.innerWidth;
  const now = () => clampLiveWidth(savedLiveWidth(store()) || mine || LIVE_W_DEFAULT, avail());
  const show = (w) => {
    column.style.setProperty('--livew', `${w}px`);
    grip.ariaValueNow = String(w);
    grip.ariaValueMin = String(LIVE_W_MIN);
    grip.ariaValueMax = String(clampLiveWidth(1e6, avail()));
  };
  const set = (w) => {
    mine = clampLiveWidth(w, avail());
    saveLiveWidth(store(), mine);
    show(mine);
  };
  // The saved width is clamped to the window each time, not overwritten.
  const fit = () => {
    if (!from) show(now());
  };
  fit();
  grip.addEventListener('pointerdown', (e) => {
    if (e.button !== undefined && e.button !== 0) return;
    from = { x: e.clientX, w: now(), to: now() };
    if (grip.setPointerCapture) grip.setPointerCapture(e.pointerId);
    column.classList.add('sizing');
    e.preventDefault();
  });
  grip.addEventListener('pointermove', (e) => {
    if (!from) return;
    from.to = clampLiveWidth(from.w + (from.x - e.clientX), avail());
    show(from.to);
  });
  const end = () => {
    if (!from) return;
    const { to } = from;
    from = null;
    column.classList.remove('sizing');
    set(to);
  };
  for (const t of ['pointerup', 'pointercancel', 'lostpointercapture']) grip.addEventListener(t, end);
  grip.addEventListener('keydown', (e) => {
    const to = { ArrowLeft: now() + LIVE_W_STEP, ArrowRight: now() - LIVE_W_STEP, Home: LIVE_W_MIN, End: 1e6, Escape: LIVE_W_DEFAULT, Enter: LIVE_W_DEFAULT }[e.key];
    if (to === undefined) return;
    set(Math.max(to, 1));
    e.preventDefault();
  });
  grip.addEventListener('dblclick', () => set(LIVE_W_DEFAULT));
  window.addEventListener('resize', fit);
  return { sizing: () => !!from, fit };
}

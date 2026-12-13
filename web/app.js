'use strict';
/* Get Out 123 · 前端交互（原生 JS，零依赖、零外部请求，只调 CONTRACT.md 里的接口） */
(function () {
  /* =========================================================
     0. 工具
     ========================================================= */
  var NB = new Intl.NumberFormat('zh-CN');
  var N1 = new Intl.NumberFormat('zh-CN', { minimumFractionDigits: 1, maximumFractionDigits: 1 });
  var TIME_FMT = new Intl.DateTimeFormat('zh-CN', {
    timeZone: 'Asia/Shanghai', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false
  });
  var ESC_MAP = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' };

  function $(sel, root) { return (root || document).querySelector(sel); }
  function $$(sel, root) { return Array.prototype.slice.call((root || document).querySelectorAll(sel)); }
  function pad2(n) { return (n < 10 ? '0' : '') + n; }
  function esc(v) {
    return String(v === null || v === undefined ? '' : v).replace(/[&<>"']/g, function (c) { return ESC_MAP[c]; });
  }
  function ico(name, cls) {
    return '<svg class="ico ' + (cls || '') + '" aria-hidden="true"><use href="#i-' + name + '"></use></svg>';
  }
  function setText(sel, txt) {
    var el = $(sel);
    if (el && el.textContent !== txt) el.textContent = txt;
  }

  /* 体积：42.6 GB */
  function fmtBytes(b) {
    var v = Number(b);
    if (!isFinite(v) || v <= 0) return '0 B';
    var units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
    var i = 0;
    while (v >= 1024 && i < units.length - 1) { v = v / 1024; i++; }
    return (i === 0 ? NB.format(Math.round(v)) : N1.format(v)) + ' ' + units[i];
  }
  function fmtNum(n) {
    var v = Number(n);
    return isFinite(v) ? NB.format(v) : '—';
  }
  function fmtSpeed(bps) {
    var v = Number(bps);
    if (!isFinite(v) || v <= 0) return '—';
    return fmtBytes(v) + '/s';
  }
  /* 时长：5h 35m / 19m 42s */
  function fmtDur(sec) {
    var s = Math.max(0, Math.round(Number(sec) || 0));
    var d = Math.floor(s / 86400);
    var h = Math.floor((s % 86400) / 3600);
    var m = Math.floor((s % 3600) / 60);
    var r = s % 60;
    if (d > 0) return d + 'd ' + h + 'h';
    if (h > 0) return h + 'h ' + m + 'm';
    if (m > 0) return m + 'm ' + r + 's';
    return r + 's';
  }
  /* 偏差：+0.03s */
  function fmtOffset(ms) {
    var v = Number(ms);
    if (!isFinite(v)) return '—';
    var s = v / 1000;
    return (s >= 0 ? '+' : '-') + Math.abs(s).toFixed(2) + 's';
  }
  function fmtAgo(sec) {
    var s = Number(sec);
    if (!isFinite(s) || s < 0) return '—';
    if (s < 60) return Math.round(s) + ' 秒前';
    if (s < 3600) return Math.round(s / 60) + ' 分钟前';
    if (s < 86400) return Math.round(s / 3600) + ' 小时前';
    return Math.round(s / 86400) + ' 天前';
  }
  function fmtTime(iso) {
    var t = Date.parse(iso);
    if (!isFinite(t)) return '—';
    try { return TIME_FMT.format(new Date(t)); } catch (e) { return '—'; }
  }
  /* 北京时间的年月日时分秒（不依赖本地时区） */
  function bjParts(ms) {
    var d = new Date(ms + 8 * 3600000);
    return {
      y: d.getUTCFullYear(), mo: d.getUTCMonth() + 1, d: d.getUTCDate(),
      h: d.getUTCHours(), mi: d.getUTCMinutes(), s: d.getUTCSeconds()
    };
  }

  /* =========================================================
     1. 全局状态
     ========================================================= */
  var App = {
    route: '',
    status: null,
    phase: 'idle',
    statusFails: 0,
    statusTimer: null,
    pageTimer: null,
    scanTimer: null,
    estTimer: null,
    qrTimer: null,
    qrUniID: '',
    toastSeq: 0,
    clockBase: 0,
    clockAt: 0,
    settings: null,
    autoPick: null,
    version: null,
    rootTotal: null,
    rootErr: '',        /* 统计根目录文件数失败时的错误码，决定副文案怎么说 */
    quickPaths: null,    /* 旧字段，实际用 fsMeta */
    fsMeta: null,        /* /api/fs/list 顶层：downloads / homeCandidates / roots */
    sel: new Map(),      /* fileId(String) -> /api/files 的原始条目，跨目录累积 */
    selParent: '',       /* 选择起始目录，作为请求里的可选兜底 */
    est: null,
    estState: 'idle',    /* idle | running | ready | error */
    precheck: null,      /* POST /api/files/precheck 的原始响应 */
    precheckState: 'idle',
    precheckMode: '',     /* 'selected' | 'all'：两个按钮各按自己的模式显示进度 */
    precheckScanned: 0,   /* 一键预检：已扫描条目数（来自 page.scanned） */
    precheckTotal: 0,     /* 一键预检：该目录总条目数（来自 summary.total） */
    traffic: null,       /* GET /api/traffic 的原始响应 */
    trafficAt: 0,
    scan: null,          /* {done,total}，来自 /api/files/scan-progress */
    space: null,
    modal: null,
    taskFilter: 'all',
    paused: new Set(),   /* 暂停后本地记住，轮询回来仍是 waiting 时也能给出「继续」 */
    loading: {}
  };
  var Dir = { parentId: '0', stack: [{ id: '0', name: '云盘根目录' }], items: [], page: 1, next: '-1', total: 0, error: '', errorCode: '' };
  var Tasks = { items: [], summary: { waiting: 0, downloading: 0, done: 0, failed: 0 }, error: '', speed: 0 };
  var Browser = { path: '', parent: '', roots: [], dirs: [] };

  var PHASE = {
    idle: { label: '待机', kind: 'neutral' },
    scanning: { label: '扫描中', kind: 'info' },
    waiting_window: { label: '等待闲时', kind: 'warn' },
    downloading: { label: '下载中', kind: 'ok' },
    paused: { label: '已暂停', kind: 'warn' },
    stopping: { label: '正在停止', kind: 'warn' }
  };
  var ST = {
    waiting: { label: '等待', kind: 'neutral', bar: 'neutral' },
    waiting_window: { label: '等待闲时', kind: 'warn', bar: 'warn' },
    downloading: { label: '下载中', kind: 'ok', bar: '' },
    verifying: { label: '校验中', kind: 'info', bar: 'info' },
    paused: { label: '已暂停', kind: 'warn', bar: 'warn' },
    done: { label: '完成', kind: 'ok', bar: '' },
    failed: { label: '失败', kind: 'danger', bar: 'danger' },
    not_eligible: { label: '不在免费范围', kind: 'warn', bar: 'warn' },
    skipped: { label: '已跳过', kind: 'neutral', bar: 'neutral' }
  };

  /* 后端口径：窗口外的任务状态一律保持 waiting，「现在不是闲时」由全局 phase=waiting_window 表达；
     waiting_window 只留给真正被挂起的情况（5113 流量不足、登录失效、下载被窗口硬停打断）。
     所以任务行文案按 phase 走，不要直接按 status 写死，否则两套说法会打架。 */
  function taskStateMeta(status) {
    if (status === 'waiting' && App.phase === 'waiting_window') {
      return { label: '等待闲时', kind: 'warn', bar: 'warn' };
    }
    return ST[status] || { label: status || '未知', kind: 'neutral', bar: 'neutral' };
  }

  /* =========================================================
     2. 接口层
     ========================================================= */
  function ApiError(code, message, hint, status) {
    this.name = 'ApiError';
    this.code = code || 'UNKNOWN';
    this.message = message || '请求失败';
    this.hint = hint || '';
    this.status = status || 0;
  }
  ApiError.prototype = Object.create(Error.prototype);
  ApiError.prototype.constructor = ApiError;

  function request(path, opts) {
    opts = opts || {};
    var method = opts.method || 'GET';
    var timeout = opts.timeout || 15000;
    var toastOnError = opts.toastOnError !== false;
    var ctrl = new AbortController();
    var timer = setTimeout(function () { ctrl.abort(); }, timeout);
    var headers = { 'Accept': 'application/json' };
    if (opts.body !== undefined) headers['Content-Type'] = 'application/json';

    // 飞牛网关会在 URL 前加 /app/getout123，所以统一走相对路径：
    // 页面地址以 / 结尾时 'api/xxx' 会落到应用前缀下；桌面版（根路径）同样正确。
    var url = path.replace(/^\//, '');
    return fetch(url, {
      method: method,
      headers: headers,
      body: opts.body !== undefined ? JSON.stringify(opts.body) : undefined,
      signal: ctrl.signal,
      cache: 'no-store'
    }).catch(function (err) {
      clearTimeout(timer);
      var msg = err && err.name === 'AbortError' ? '请求超时' : '无法连接到本地服务';
      var e = new ApiError('NETWORK', msg, '请确认应用仍在运行；若刚启动，稍等几秒再试。', 0);
      if (toastOnError) toast('danger', e.message, e.hint);
      throw e;
    }).then(function (res) {
      clearTimeout(timer);
      return res.text().then(function (text) {
        var data = null;
        if (text) { try { data = JSON.parse(text); } catch (e2) { data = null; } }
        if (!res.ok || (data && data.error)) {
          var errObj = (data && data.error) || {};
          var e = new ApiError(
            errObj.code || ('HTTP_' + res.status),
            errObj.message || ('请求失败（HTTP ' + res.status + '）'),
            errObj.hint || '',
            res.status
          );
          if (toastOnError) toast('danger', e.message, e.hint);
          throw e;
        }
        return data === null ? {} : data;
      });
    });
  }

  /* 选中项里是否含文件夹 —— estimate 与 tasks 必须用同一个值，
     否则后端的选择集指纹对不上，会退化成同步 walk（结果正确但慢）。 */
  function hasFolders(files) {
    var has = false;
    (files || []).forEach(function (f) { if (Number(f.type) === 1) has = true; });
    return has;
  }

  var api = {
    status: function () { return request('/api/status', { toastOnError: false }); },
    loginStart: function () { return request('/api/login/qr/start', { method: 'POST', body: {} }); },
    loginPoll: function (uniID) {
      return request('/api/login/qr/poll?uniID=' + encodeURIComponent(uniID), { toastOnError: false });
    },
    loginToken: function (token) { return request('/api/login/token', { method: 'POST', body: { token: token } }); },
    logout: function () { return request('/api/logout', { method: 'POST', body: {} }); },
    files: function (parentId, page, limit) {
      return request('/api/files?parentId=' + encodeURIComponent(parentId) + '&page=' + page + '&limit=' + (limit || 100), { toastOnError: false });
    },
    /* 契约 v1.1：files 数组必带完整条目（fileId/name/size/type/etag/s3keyFlag） */
    estimate: function (files, parentId) {
      return request('/api/files/estimate', {
        method: 'POST',
        body: { files: files, parentId: parentId || '0', includeFolders: hasFolders(files) },
        toastOnError: false,
        timeout: 60000
      });
    },
    scanProgress: function () { return request('/api/files/scan-progress', { toastOnError: false }); },
    /* 预检：建任务前问后端「哪些是本人首传、现在能免费」，字段以后端为准 */
    precheck: function (body) {
      /* 后端是逐个文件去问 123（约 200ms/项），200 项要 40 秒，
         默认 15 秒超时会在 75 项以上必然失败，所以这里放宽到 120 秒。 */
      return request('/api/files/precheck', {
        method: 'POST',
        body: body || {},
        timeout: 120000
      });
    },
    traffic: function () { return request('/api/traffic', { toastOnError: false }); },
    autoPick: function () { return request('/api/auto-pick', { toastOnError: false }); },
    setAutoPick: function (patch) { return request('/api/auto-pick', { method: 'PUT', body: patch }); },
    createTasks: function (files, parentId, destPath, preserveStructure) {
      /* includeFolders 必须与 estimate 传同一个值：后端用它做选择集指纹，
         两边不一致就走回同步 walk（结果仍正确，但会慢）。 */
      return request('/api/tasks', {
        method: 'POST',
        body: { files: files, parentId: parentId || '0', destPath: destPath,
                preserveStructure: !!preserveStructure, includeFolders: hasFolders(files) },
        timeout: 120000
      });
    },
    tasks: function () { return request('/api/tasks?status=all', { toastOnError: false }); },
    taskAction: function (id, action, body) {
      return request('/api/tasks/' + encodeURIComponent(id) + '/' + action, { method: 'POST', body: body || {} });
    },
    clearDone: function () { return request('/api/tasks/clear-done', { method: 'POST', body: {} }); },
    clearAll: function () { return request('/api/tasks/clear-all', { method: 'POST', body: {} }); },
    settings: function () { return request('/api/settings'); },
    saveSettings: function (patch) { return request('/api/settings', { method: 'PUT', body: patch }); },
    clockSync: function () { return request('/api/settings/clock/sync', { method: 'POST', body: {} }); },
    fsList: function (path) {
      return request('/api/fs/list?path=' + encodeURIComponent(path || ''), { toastOnError: false });
    },
    fsCheck: function (path) { return request('/api/fs/check', { method: 'POST', body: { path: path }, toastOnError: false }); },
    /* 用户已授权给本应用的目录（飞牛开放 API）。桌面版返回 available:false。 */
    fsAuthorized: function () {
      return request('/api/fs/authorized', { toastOnError: false });
    },
    mkdir: function (path) { return request('/api/fs/mkdir', { method: 'POST', body: { path: path } }); },
    version: function () { return request('/api/version', { toastOnError: false }); },
    quit: function () { return request('/api/app/quit', { method: 'POST', body: {} }); }
  };

  /* =========================================================
     3. Toast / 弹层
     ========================================================= */
  function toast(kind, text, hint) {
    var box = $('#toasts');
    if (!box) return;
    var iconName = kind === 'ok' ? 'check' : 'alert';
    var el = document.createElement('div');
    el.className = 'toast toast-' + (kind || 'info');
    el.innerHTML =
      '<span class="toast-ico">' + ico(iconName) + '</span>' +
      '<div class="toast-body"><div class="toast-text">' + esc(text) + '</div>' +
      (hint ? '<div class="toast-hint">' + esc(hint) + '</div>' : '') + '</div>' +
      '<button class="toast-x" type="button" aria-label="关闭提示">' + ico('x') + '</button>';
    el.querySelector('.toast-x').addEventListener('click', function () { el.remove(); });
    box.appendChild(el);
    while (box.children.length > 4) box.removeChild(box.firstChild);
    setTimeout(function () { if (el.parentNode) el.remove(); }, hint ? 7000 : 4500);
  }

  function openModal(html, opts) {
    opts = opts || {};
    var root = $('#modal-root');
    root.innerHTML = '<div class="backdrop">' + html + '</div>';
    var backdrop = root.firstChild;

    function onKey(e) {
      if (e.key === 'Escape') { e.stopPropagation(); close(); }
    }
    function close() {
      document.removeEventListener('keydown', onKey, true);
      root.innerHTML = '';
      if (App.modal && App.modal.close === close) App.modal = null;
      if (opts.onClose) opts.onClose();
    }
    document.addEventListener('keydown', onKey, true);
    backdrop.addEventListener('mousedown', function (e) {
      if (e.target === backdrop) close();
    });
    /* 聚焦弹层容器本身：键盘/Esc 可用，又不会给关闭按钮画一圈焦点环 */
    var box = root.querySelector('.modal');
    if (box) {
      box.setAttribute('tabindex', '-1');
      try { box.focus({ preventScroll: true }); } catch (e) { box.focus(); }
    }
    App.modal = { root: root, close: close };
    return App.modal;
  }

  function confirmDialog(title, desc, okText, danger) {
    return new Promise(function (resolve) {
      var m = openModal(
        '<div class="modal" role="dialog" aria-modal="true" aria-label="' + esc(title) + '">' +
          '<div class="modal-head"><h2>' + esc(title) + '</h2>' +
            '<button class="btn-icon" type="button" data-act="modal-close" aria-label="关闭">' + ico('x') + '</button></div>' +
          '<div class="modal-body"><p class="confirm-desc">' + esc(desc) + '</p></div>' +
          '<div class="modal-foot modal-foot-end">' +
            '<button class="btn" type="button" data-act="modal-close">取消</button>' +
            '<button class="btn ' + (danger ? 'btn-danger' : 'btn-primary') + '" type="button" id="confirm-ok">' + esc(okText || '确定') + '</button>' +
          '</div>' +
        '</div>',
        { onClose: function () { resolve(false); } }
      );
      var ok = m.root.querySelector('#confirm-ok');
      if (ok) ok.addEventListener('click', function () { resolve(true); m.close(); });
    });
  }

  /* =========================================================
     4. 顶栏时钟（本地推算，不每秒请求）
     ========================================================= */
  function setClockBase(iso) {
    var t = Date.parse(iso);
    if (isFinite(t)) { App.clockBase = t; App.clockAt = Date.now(); }
  }
  function clockNow() {
    if (!App.clockBase) return Date.now();
    return App.clockBase + (Date.now() - App.clockAt);
  }
  function renderClockText() {
    var p = bjParts(clockNow());
    var txt = p.y + '-' + pad2(p.mo) + '-' + pad2(p.d) + ' ' + pad2(p.h) + ':' + pad2(p.mi) + ':' + pad2(p.s);
    setText('#clock-time', txt);
    var st = App.status;
    var off = '—';
    if (st && st.clock) off = st.clock.synced === false ? '未校时' : fmtOffset(st.clock.offsetMs);
    setText('#clock-off', off);
    return p;
  }
  function tickClock() {
    var p = renderClockText();
    var ptr = $('#tl-now');
    if (ptr) {
      var frac = (p.h * 3600 + p.mi * 60 + p.s) / 86400;
      ptr.style.left = (frac * 100).toFixed(3) + '%';
      setText('#tl-now-label', pad2(p.h) + ':' + pad2(p.mi));
    }
    if (App.route === 'overview' && App.status) patchWindowMeta();
  }

  /* =========================================================
     5. 状态轮询
     ========================================================= */
  function setStatusPoll(ms) {
    if (App.statusTimer) { clearInterval(App.statusTimer); App.statusTimer = null; }
    if (ms > 0) {
      App.statusTimer = setInterval(function () { refreshStatus(true); }, ms);
    }
  }
  function refreshStatus(silent) {
    return api.status().then(function (st) {
      if (!st || typeof st !== 'object') throw new ApiError('BAD_RESPONSE', '状态数据异常');
      if (st.window && st.window.phase) App.phase = st.window.phase;
      App.status = st;
      App.statusFails = 0;
      setClockBase(st.serverTime);
      onStatusUpdate(st);
      /* 流量余额跟 status 一个节奏查，但后端有 60s 缓存，这里再节流到 5s 一次 */
      if (App.route === 'overview' && Date.now() - App.trafficAt > 4000) refreshTraffic();
      return st;
    }).catch(function (err) {
      App.statusFails++;
      if (App.statusFails === 2) toast('warn', '与本地服务连接中断', '正在自动重试；界面上的数字可能不是最新的。');
      if (!silent) throw err;
      return null;
    });
  }
  function onStatusUpdate(st) {
    if (App.route === 'overview') patchOverview(st);
    if (App.route === 'tasks') {
      Tasks.speed = Number((st.queue && st.queue.speedBps) || 0);
      patchTaskSummary();
    }
    if (App.route === 'settings') patchClockCard();
  }

  /* =========================================================
     6. 概览
     ========================================================= */
  function metricCard(label, valId, subId) {
    return '<section class="card metric">' +
      '<div class="metric-label">' + esc(label) + '</div>' +
      '<div class="metric-value" id="' + valId + '">—</div>' +
      '<div class="metric-sub" id="' + subId + '">—</div>' +
    '</section>';
  }

  function overviewShell() {
    var ticks = '';
    for (var i = 0; i < 9; i++) {
      ticks += '<span class="tl-tick' + (i % 2 ? ' alt' : '') + '" style="left:' + (i * 12.5) + '%"></span>';
    }
    var labels = ['00:00', '03:00', '06:00', '09:00', '12:00', '15:00', '18:00', '21:00', '24:00']
      .map(function (t, i) { return '<span' + (i % 2 ? ' class="alt"' : '') + '>' + t + '</span>'; }).join('');

    return '<div class="page">' +
      '<div class="page-head">' +
        '<div><h1>123网盘文件自动取回</h1><p class="sub">闲时自动取回，白天不用守着电脑</p></div>' +
        '<div class="head-actions"><button class="btn btn-ghost" type="button" data-act="refresh-status">' + ico('refresh') + ' 刷新</button></div>' +
      '</div>' +
      '<div class="banner is-hidden" id="ov-error">' + ico('alert') +
        '<div><b>读取状态失败</b><p>请确认本地服务已启动，然后点右上角「刷新」。</p></div></div>' +
      '<section class="card login-bar" id="login-bar">' +
        '<div class="lb-main"><i class="dot dot-idle"></i><b>正在读取登录状态…</b></div>' +
      '</section>' +
      '<section class="card">' +
        '<div class="card-head">' +
          '<div><h2>闲时窗口</h2><p class="card-sub">每天 02:00 – 09:00 · 免费下载时段</p></div>' +
          '<span class="chip chip-neutral" id="phase-chip">待机</span>' +
        '</div>' +
        '<div class="window-body">' +
          '<div class="timeline">' +
            '<div class="tl-wrap">' +
              '<div class="tl-track">' +
                ticks +
                '<div class="tl-band" style="left:8.3333%;width:29.1667%"><span>免费时段 02:00–09:00</span></div>' +
              '</div>' +
              '<div class="tl-now" id="tl-now"><span class="tl-now-label" id="tl-now-label">--:--</span></div>' +
            '</div>' +
            '<div class="tl-scale">' + labels + '</div>' +
          '</div>' +
          '<div class="window-meta">' +
            '<div class="wm-label" id="wm-sub">距下次闲时</div>' +
            '<div class="wm-value" id="wm-value">—</div>' +
            '<div class="wm-note" id="wm-note"></div>' +
          '</div>' +
        '</div>' +
      '</section>' +
      '<div class="metrics">' +
        metricCard('云盘文件数', 'm-files', 'm-files-sub') +
        metricCard('待取回总体积', 'm-bytes', 'm-bytes-sub') +
        metricCard('目标盘可用空间', 'm-free', 'm-free-sub') +
        metricCard('下载流量余额', 'm-traffic', 'm-traffic-sub') +
      '</div>' +
      '<div id="autopick-box" class="ap-slot"></div>' +
      '<section class="card">' +
        '<div class="card-head">' +
          '<div><h2>当前任务</h2><p class="card-sub" id="q-sub">队列情况</p></div>' +
          '<a class="btn btn-ghost" href="#/tasks">查看任务</a>' +
        '</div>' +
        '<div id="q-body"></div>' +
      '</section>' +
    '</div>';
  }

  function winBounds(w) {
    if (!w) return null;
    var parse = function (str) {
      var m = /^(\d{1,2}):(\d{2})$/.exec(String(str || ''));
      return m ? Number(m[1]) * 3600 + Number(m[2]) * 60 : null;
    };
    var s = parse(w.start);
    var e = parse(w.end);
    if (s === null || e === null || e <= s) return null;
    return { s: s, e: e };
  }

  function patchWindowMeta() {
    var st = App.status;
    if (!st) return;
    var b = winBounds(st.window);
    var label = $('#wm-sub');
    var val = $('#wm-value');
    var note = $('#wm-note');
    if (!b || !val) return;

    var p = bjParts(clockNow());
    var sec = p.h * 3600 + p.mi * 60 + p.s;
    var inWin = sec >= b.s && sec < b.e;
    var remain;
    if (inWin) remain = b.e - sec;
    else if (sec < b.s) remain = b.s - sec;
    else remain = 86400 - sec + b.s;

    setText('#wm-value', fmtDur(remain));
    if (label) setText('#wm-sub', inWin ? '距闲时结束' : '距下次闲时');
    if (note) setText('#wm-note', inWin ? '现在处于免费时段，下载不占自用流量' : '到 02:00 会自动开始取回');
  }

  function patchQueue(s) {
    var q = s.queue || {};
    var box = $('#q-body');
    if (!box) return;

    var waiting = Number(q.waiting || 0);
    var downloading = Number(q.downloading || 0);
    var done = Number(q.done || 0);
    var failed = Number(q.failed || 0);
    var all = waiting + downloading + done + failed;
    var tb = Number(q.totalBytes || 0);
    var db = Number(q.doneBytes || 0);
    var speed = Number(q.speedBps || 0);

    if (all === 0 && tb === 0) {
      if (box.dataset.key !== 'empty') {
        box.dataset.key = 'empty';
        box.innerHTML = '<div class="empty-state">' + ico('cloud-download') +
          '<p>还没有取回任务</p><a class="btn btn-primary" href="#/retrieve">去勾选文件</a></div>';
      }
      setText('#q-sub', '暂无进行中的任务');
      return;
    }

    var pct = tb > 0 ? Math.min(100, (db / tb) * 100) : 0;
    var eta = speed > 0 && tb > db ? (tb - db) / speed : 0;
    var key = [downloading, waiting, done, failed, Math.round(tb), Math.round(db), Math.round(speed)].join('|');
    if (box.dataset.key === key) {
      var barEl = box.querySelector('.bar > i');
      if (barEl) barEl.style.width = pct.toFixed(2) + '%';
      return;
    }
    box.dataset.key = key;
    box.innerHTML =
      '<div class="prog-head">' +
        '<span>正在取回 <b>' + fmtNum(downloading) + '</b> / ' + fmtNum(waiting + downloading) + '</span>' +
        '<span class="num">' + fmtBytes(db) + ' / ' + fmtBytes(tb) + ' · ' + N1.format(pct) + '%</span>' +
      '</div>' +
      '<div class="bar"><i style="width:' + pct.toFixed(2) + '%"></i></div>' +
      '<div class="prog-stats">' +
        '<span>速度 ' + fmtSpeed(speed) + '</span>' +
        '<span>预计剩余 ' + (eta > 0 ? fmtDur(eta) : '—') + '</span>' +
        '<span>已完成 ' + fmtNum(done) + '</span>' +
        '<span>失败 ' + fmtNum(failed) + '</span>' +
      '</div>';
    setText('#q-sub', '共 ' + fmtNum(all) + ' 个任务');
  }

  function patchOverview(s) {
    s = s || {};
    var q = s.queue || {};
    var acc = s.account || {};
    var disk = s.disk || {};
    var w = s.window || {};

    /* 夜间自动取回的状态随 status 一起回来，不用额外请求 */
    if (s.autoPick) {
      App.autoPick = s.autoPick;
      renderAutoPick();
    }

    var chip = $('#phase-chip');
    if (chip) {
      var meta = PHASE[w.phase] || PHASE.idle;
      if (chip.textContent !== meta.label) chip.textContent = meta.label;
      var cls = 'chip chip-' + meta.kind;
      if (chip.className !== cls) chip.className = cls;
    }

    setText('#m-files', App.rootTotal === null || App.rootTotal < 0 ? '—' : fmtNum(App.rootTotal));
    if (App.rootTotal !== null && App.rootTotal < 0) {
      var why = '暂时读不到文件数';
      if (App.rootErr === 'NO_LOGIN') why = '未登录，登录后可统计';
      else if (App.rootErr === 'SIGN_CHANGED') why = '123 接口已变更，暂时读不到';
      else if (App.rootErr === 'RISK_CONTROL') why = '触发风控，暂时读不到';
      else if (App.rootErr === 'NETWORK') why = '本地服务未响应';
      else if (acc.loggedIn === false) why = '未登录，登录后可统计';
      setText('#m-files-sub', why);
    } else {
      setText('#m-files-sub', Number(acc.total) > 0
        ? '已用 ' + fmtBytes(acc.used) + ' / ' + fmtBytes(acc.total)
        : (acc.loggedIn === false ? '未登录' : '账号容量未知'));
    }
    setText('#m-bytes', fmtBytes(q.totalBytes));
    setText('#m-bytes-sub', fmtNum(q.waiting) + ' 个任务等待取回');
    setText('#m-free', disk.free === undefined ? '—' : fmtBytes(disk.free));
    setText('#m-free-sub', Number(disk.total) > 0
      ? (disk.path || '未设置目标盘') + ' · 共 ' + fmtBytes(disk.total)
      : (disk.path || '未设置目标盘'));
    var freeSub = $('#m-free-sub');
    if (freeSub) freeSub.title = (disk.path || '') + (Number(disk.total) > 0 ? '（共 ' + fmtBytes(disk.total) + '）' : '');

    patchTraffic();

    patchQueue(s);
    patchWindowMeta();
    patchLoginBar();
  }

  /* 概览页顶部的登录状态条：一眼看清登没登、该点哪里 */
  /* 下载流量余额：只显示后端真给的数字，available:false 就写「查询不可用」，不拿 0 冒充 */
  function patchTraffic() {
    var val = $('#m-traffic');
    var sub = $('#m-traffic-sub');
    if (!val || !sub) return;
    var tr = App.traffic;

    if (!tr) {
      val.textContent = '—';
      val.className = 'metric-value';
      sub.textContent = '正在查询…';
      return;
    }
    if (tr.available === false) {
      val.textContent = '—';
      val.className = 'metric-value';
      sub.textContent = '查询不可用';
      return;
    }
    var bal = Number(tr.balance);
    if (!isFinite(bal)) bal = 0;
    val.textContent = fmtBytes(bal);
    val.className = 'metric-value' + (bal <= 0 ? ' is-warn' : '');
    sub.textContent = bal <= 0
      ? '用完后需购买，或等闲时下自己首传的文件'
      : '闲时下本人首传文件不扣此额度';
  }

  function refreshTraffic() {
    return api.traffic().then(function (tr) {
      App.traffic = tr || {};
      App.trafficAt = Date.now();
      if (App.route === 'overview') patchTraffic();
      return tr;
    }).catch(function () { return null; });
  }

  function patchLoginBar() {
    var box = $('#login-bar');
    if (!box) return;
    var st = App.status;
    if (!st || !st.account) return;              /* 状态还没回来，保留占位文案 */
    var acc = st.account;
    var s = App.settings || {};
    var loggedIn = acc.loggedIn !== undefined ? !!acc.loggedIn : !!s.loggedIn;
    var nick = acc.nickname || '';
    var key = (loggedIn ? '1' : '0') + '|' + nick;
    if (box.dataset.key === key) return;
    box.dataset.key = key;

    if (loggedIn) {
      box.innerHTML =
        '<div class="lb-main"><i class="dot dot-ok"></i>' +
          '<b>已登录' + (nick ? ' · ' + esc(nick) : '') + '</b>' +
          '<span class="lb-sub">云盘数据可用</span>' +
        '</div>' +
        '<button class="btn btn-ghost btn-sm" type="button" data-act="logout">退出</button>';
    } else {
      box.innerHTML =
        '<div class="lb-main"><i class="dot dot-warn"></i>' +
          '<b>未登录，云盘数据不可用</b>' +
          '<span class="lb-sub">取回和文件列表都依赖登录</span>' +
        '</div>' +
        '<button class="btn btn-primary btn-sm" type="button" data-act="open-login">' + ico('qr') + ' 扫码登录</button>';
    }
  }

  function enterOverview() {
    $('#view').innerHTML = overviewShell();
    renderClockText();
    tickClock();
    patchTraffic();      /* 有上次结果就先显示，避免闪「—」 */
    refreshTraffic();
    refreshAutoPick();

    return refreshStatus(false).then(function (st) {
      if (st && App.route === 'overview') patchOverview(st);
    }).catch(function () {
      var b = $('#ov-error');
      if (b) b.classList.remove('is-hidden');
      patchOverview(App.status || {});
    }).then(function () {
      if (App.rootTotal !== null || App.route !== 'overview') return;
      return api.files('0', 1, 1).then(function (d) {
        App.rootTotal = typeof d.total === 'number' ? d.total : (Array.isArray(d.items) ? d.items.length : null);
        App.rootErr = '';
        if (App.route === 'overview') patchOverview(App.status || {});
      }).catch(function (err) {
        App.rootTotal = -1;
        App.rootErr = (err && err.code) || '';
        if (App.route === 'overview') patchOverview(App.status || {});
      });
    });
  }

  /* =========================================================
     7. 取回
     ========================================================= */
  function destPath() {
    if (App.settings && App.settings.destPath) return App.settings.destPath;
    if (App.status && App.status.disk && App.status.disk.path) return App.status.disk.path;
    return '';
  }

  function retrieveShell() {
    return '<div class="page retrieve-page">' +
      '<div class="page-head">' +
        '<div><h1>取回</h1><p class="sub">勾选文件或整个文件夹，加入取回队列</p></div>' +
        '<div class="head-actions">' +
          '<button class="btn btn-ghost" type="button" data-act="refresh-files">' + ico('refresh') + ' 刷新</button>' +
        '</div>' +
      '</div>' +
      '<div class="split">' +
        '<aside class="card dirpanel">' +
          '<div class="card-head">' +
            '<div><h2>云盘目录</h2><p class="card-sub" id="dir-count">—</p></div>' +
            '<div class="head-actions">' +
              '<button class="btn btn-ghost btn-xs" type="button" data-act="select-dirs">全选目录</button>' +
              '<button class="btn-icon" type="button" data-act="dir-up" aria-label="返回上一级">' + ico('arrow-up') + '</button>' +
            '</div>' +
          '</div>' +
          '<div class="crumbs" id="crumbs"></div>' +
          '<div class="dirls" id="dirls"></div>' +
        '</aside>' +
        '<section class="card filepanel">' +
          '<div class="card-head">' +
            '<div><h2 id="cur-name">根目录</h2><p class="card-sub" id="cur-meta">—</p></div>' +
            '<div class="head-actions">' +
              '<button class="btn btn-ghost" type="button" data-act="select-page">全选本页文件</button>' +
              '<button class="btn btn-ghost" type="button" data-act="clear-sel">清空选择</button>' +
            '</div>' +
          '</div>' +
          '<p class="hint-line" id="cur-hint">勾选左侧文件夹可递归取回整个目录。注意：只有你自己首次上传的文件在闲时才免费，转存的文件照样扣流量。</p>' +
          '<div class="ftable" id="ftable"></div>' +
          '<div class="load-more" id="load-more"></div>' +
        '</section>' +
      '</div>' +
      /* 预检栏：独立一层放在操作条上方，跨左右两栏 */
      '<section class="pbar" id="pbar">' +
        '<div class="pbar-btns">' +
          '<button class="btn btn-ghost" type="button" data-act="precheck" id="precheck-btn" disabled>预检</button>' +
          '<button class="btn btn-ghost" type="button" data-act="precheck-all" id="precheck-all-btn" disabled>一键预检全部</button>' +
        '</div>' +
        '<div class="pbar-mid" id="precheck">' +
          '<div class="pbar-line is-muted" id="pc-line">还没有预检</div>' +
          '<div class="pbar-sub" id="pc-sub"></div>' +
        '</div>' +
        '<div class="pbar-right">' +
          '<button class="btn btn-ghost" type="button" data-act="auto-pick-open" id="autopick-btn" title="到 02:00 自动预检并把能免费取回的文件自动下载">夜间自动取回</button>' +
          '<button class="btn btn-ghost" type="button" data-act="select-free" id="free-btn" hidden>全选可免费</button>' +
        '</div>' +
      '</section>' +
      '<div class="actionbar">' +
        '<div class="ab-row">' +
          '<div class="ab-left">' +
            '<div class="ab-sel"><b id="sel-count">已选 0 个</b>' +
              '<span class="ab-bytes" id="sel-bytes">0 B</span>' +
              '<span class="ab-prog is-hidden" id="sel-prog"><i></i></span>' +
              '<span class="ab-scan" id="sel-scan"></span></div>' +
            '<div class="ab-dest">' +
              '<button class="btn btn-sm" type="button" id="dest-choose" data-act="choose-dest" ' +
                'title="用系统文件选择器挑目录：飞牛上可直接选「我的文件」「外接存储」「远程挂载」">' +
                ico('folder') + ' 选择位置</button>' +
              '<button class="ab-path-btn" type="button" id="dest-pick" data-act="open-browser" title="在应用内浏览目录">' +
                '<span class="ab-label">保存到</span>' +
                '<span class="ab-path" id="dest-path">—</span>' +
                ico('pencil', 'ico-edit') +
              '</button>' +
              '<span class="ab-note is-muted" id="space-note">正在检查…</span>' +
            '</div>' +
          '</div>' +
          '<div class="ab-right">' +
            '<button class="btn" type="button" data-act="calc-size" id="calc-btn" disabled>计算体积</button>' +
            '<span class="ab-warn" id="vol-warn" hidden></span>' +
            '<button class="btn btn-primary" type="button" data-act="start-retrieve" id="start-btn" disabled>开始取回</button>' +
          '</div>' +
        '</div>' +
      '</div>' +
    '</div>';
  }

  function enterRetrieve() {
    $('#view').innerHTML = retrieveShell();
    renderAutoPick();
    refreshAutoPick();
    Dir.parentId = '0';
    Dir.stack = [{ id: '0', name: '云盘根目录' }];
    Dir.items = [];
    Dir.page = 1;
    Dir.next = '-1';
    Dir.total = 0;
    Dir.error = '';
    /* 选择集合跨目录保留，只有用户点「清空选择」才清；
       离开页面时正在跑的体积计算作废（后端仍会自己扫完，重新点一次即可） */
    if (App.estState === 'running') {
      App.estState = 'idle';
      App.est = null;
      App.scan = null;
      stopScanPoll();
    }

    renderSelBar();
    var ready = App.settings ? Promise.resolve() : api.settings().then(function (s) {
      App.settings = s;
    }).catch(function () { App.settings = {}; });

    return ready.then(function () {
      if (App.route !== 'retrieve') return null;
      renderSelBar();
      renderPrecheck();          /* 选择还在时把上一次的预检结论恢复出来 */
      return loadFiles(false).then(function () {
        if (App.route !== 'retrieve') return null;
        return checkDestSpace();
      });
    });
  }

  function loadFiles(append) {
    var page = append ? Dir.page + 1 : 1;
    var box = $('#ftable');
    if (!append && box) box.innerHTML = '<div class="empty-state">' + ico('loader', 'spin') + '<p>正在读取目录…</p></div>';

    return api.files(Dir.parentId, page, 100).then(function (d) {
      var items = Array.isArray(d.items) ? d.items : [];
      Dir.items = append ? Dir.items.concat(items) : items;
      Dir.page = page;
      Dir.next = d.next === undefined || d.next === null ? '-1' : String(d.next);
      Dir.total = typeof d.total === 'number' ? d.total : Dir.items.length;
      Dir.error = '';
      Dir.errorCode = '';
    }).catch(function (err) {
      Dir.error = err && err.message ? err.message : '读取目录失败';
      Dir.errorCode = (err && err.code) || '';
      if (!append) Dir.items = [];
    }).then(function () {
      if (App.route !== 'retrieve') return;
      renderCrumbs();
      renderDirList();
      renderFileTable();
      renderLoadMore();
      renderSelBar();
    });
  }

  function renderCrumbs() {
    var box = $('#crumbs');
    if (!box) return;
    box.innerHTML = Dir.stack.map(function (c, i) {
      var last = i === Dir.stack.length - 1;
      return '<button class="crumb' + (last ? ' is-current' : '') + '" type="button" data-act="crumb" data-index="' + i + '"' +
        (last ? ' aria-current="true"' : '') + '>' + esc(c.name) + '</button>' +
        (last ? '' : '<span class="crumb-sep">' + ico('chevron-right', 'ico-chev') + '</span>');
    }).join('');
  }

  function renderDirList() {
    var box = $('#dirls');
    if (!box) return;
    var dirs = Dir.items.filter(function (it) { return Number(it.type) === 1; });
    setText('#dir-count', Dir.error ? '读取失败' : ('文件夹 ' + fmtNum(dirs.length) + ' 个'));
    if (!dirs.length) {
      box.innerHTML = '<p class="panel-empty">' + (Dir.error ? esc(Dir.error) : '当前目录没有子文件夹') + '</p>';
      return;
    }
    box.innerHTML = dirs.map(function (d) {
      var key = String(d.fileId);
      var checked = App.sel.has(key);
      return '<div class="treerow' + (checked ? ' is-sel' : '') + '">' +
        '<input class="cb" type="checkbox" data-act="toggle-item" data-id="' + esc(d.fileId) + '"' +
          (checked ? ' checked' : '') + ' aria-label="递归选择文件夹 ' + esc(d.name) + '">' +
        '<button class="treerow-main" type="button" data-act="enter-dir" data-id="' + esc(d.fileId) + '" data-name="' + esc(d.name) + '" title="' + esc(d.name) + '">' +
          ico('folder') + '<span>' + esc(d.name) + '</span>' + precheckTag(d.fileId) + ico('chevron-right', 'ico-chev') +
        '</button>' +
      '</div>';
    }).join('');
  }

  function renderFileTable() {
    var box = $('#ftable');
    if (!box) return;
    var cur = Dir.stack[Dir.stack.length - 1];
    var folders = Dir.items.filter(function (it) { return Number(it.type) === 1; });
    var files = Dir.items.filter(function (it) { return Number(it.type) !== 1; });
    var more = Dir.next && Dir.next !== '-1' && Dir.next !== '';

    setText('#cur-name', cur ? cur.name : '根目录');
    if (Dir.error) {
      setText('#cur-meta', '读取失败');
    } else if (more) {
      setText('#cur-meta', '共 ' + fmtNum(Dir.total) + ' 项 · 已加载 ' + fmtNum(Dir.items.length) +
        ' 项（文件 ' + fmtNum(files.length) + ' 个、文件夹 ' + fmtNum(folders.length) + ' 个）');
    } else {
      setText('#cur-meta', '共 ' + fmtNum(Dir.total) + ' 项 · 文件 ' + fmtNum(files.length) +
        ' 个、文件夹 ' + fmtNum(folders.length) + ' 个');
    }

    if (!Dir.items.length) {
      if (Dir.errorCode === 'NO_LOGIN') {
        box.innerHTML = '<div class="empty-state">' + ico('qr') +
          '<p>' + esc(Dir.error || '还没有登录') + '</p>' +
          '<button class="btn btn-primary" type="button" data-act="open-login">扫码登录</button></div>';
        return;
      }
      box.innerHTML = '<div class="empty-state">' + ico('folder') +
        '<p>' + (Dir.error ? esc(Dir.error) : '这个目录是空的') + '</p></div>';
      return;
    }

    if (!files.length) {
      box.innerHTML = '<div class="empty-state">' + ico('folder') +
        '<p>' + (Dir.error ? esc(Dir.error) : '这个目录下没有文件，只有 ' + fmtNum(folders.length) + ' 个文件夹') + '</p>' +
        '<p class="empty-sub">在左侧勾选文件夹可以整目录递归取回</p></div>';
      return;
    }

    var html = '<div class="frow fhead"><span></span><span>名称</span><span class="fsize">大小</span></div>';
    html += files.map(function (it) {
      var checked = App.sel.has(String(it.fileId));
      return '<div class="frow' + (checked ? ' is-sel' : '') + '">' +
        '<input class="cb" type="checkbox" data-act="toggle-item" data-id="' + esc(it.fileId) + '"' +
          (checked ? ' checked' : '') + ' aria-label="选择 ' + esc(it.name) + '">' +
        '<button class="fname" type="button" data-act="toggle-item" data-id="' + esc(it.fileId) + '">' +
          ico('file') + '<span>' + esc(it.name) + '</span>' + precheckTag(it.fileId) + '</button>' +
        '<span class="fsize">' + fmtBytes(it.size) + '</span>' +
      '</div>';
    }).join('');
    box.innerHTML = html;
  }

  function renderLoadMore() {
    var box = $('#load-more');
    if (!box) return;
    var more = Dir.next && Dir.next !== '-1' && Dir.next !== '';
    box.innerHTML = more ? '<button class="btn btn-ghost" type="button" data-act="load-more">加载下一页</button>' : '';
  }

  /* 文件和文件夹共用一套勾选逻辑：
     存的是 /api/files 返回的原始条目（含 type:1 的目录条目），
     size 原样保留，递归体积由后端 estimate 统计。 */
  function toggleItem(id) {
    var key = String(id);
    if (App.sel.has(key)) {
      App.sel.delete(key);
      if (!App.sel.size) App.selParent = '';
    } else {
      var hit = null;
      Dir.items.forEach(function (it) { if (!hit && String(it.fileId) === key) hit = it; });
      if (!hit) return;
      App.sel.set(key, hit);
      if (!App.selParent) App.selParent = Dir.parentId;
    }
    paintSelection(key);
    invalidateEstimate();
  }

  /* 选中集合原样转成契约要求的 files 数组：
     size 必须与 /api/files 返回的一致，不做任何换算或四舍五入，
     否则后端 estimate 的总量会跟着错。 */
  function selFiles() {
    var list = [];
    App.sel.forEach(function (v) { list.push(v); });
    return list;
  }

  function paintSelection(id) {
    var key = String(id);
    var on = App.sel.has(key);
    ['#ftable .frow', '#dirls .treerow'].forEach(function (sel) {
      $$(sel).forEach(function (row) {
        var tag = row.querySelector('[data-id]');
        if (!tag || String(tag.getAttribute('data-id')) !== key) return;
        row.classList.toggle('is-sel', on);
        var cb = row.querySelector('.cb');
        if (cb) cb.checked = on;
      });
    });
  }

  function selectPage() {
    var added = 0;
    Dir.items.forEach(function (it) {
      if (Number(it.type) === 1) return;
      var key = String(it.fileId);
      if (App.sel.has(key)) return;
      App.sel.set(key, it);
      added++;
    });
    if (added) {
      if (!App.selParent) App.selParent = Dir.parentId;
      renderFileTable();
      invalidateEstimate();
    }
  }

  /* 全选当前目录下的所有文件夹（勾上 = 递归取回整个目录）。
     右栏只列文件，所以左栏目录必须有独立的全选 —— 否则用户得一个一个勾 24 个。 */
  function selectAllDirs() {
    var items = Dir.items || [];
    var added = 0;
    items.forEach(function (it) {
      if (Number(it.type) !== 1) return;
      var key = String(it.fileId);
      if (App.sel.has(key)) return;
      App.sel.set(key, it);
      added++;
    });
    if (added) {
      if (!App.selParent) App.selParent = Dir.parentId;
      renderDirList();
      invalidateEstimate();
      toast('ok', '已选中 ' + added + ' 个文件夹', '点「计算体积」统计总大小');
    }
  }

  function clearSel() {
    if (!App.sel.size) return;
    App.sel.clear();
    App.selParent = '';
    App.est = null;
    App.estState = 'idle';
    App.scan = null;
    stopScanPoll();
    setText('#sel-scan', '');
    renderDirList();
    renderFileTable();
    renderSelBar();
    renderPrecheck();
  }

  /* 选中变化 → 体积作废，回到「待确认」，由用户显式点「计算体积」 */
  function invalidateEstimate() {
    App.est = null;
    App.estState = 'idle';
    App.scan = null;
    stopScanPoll();
    /* 勾选变化不清理预检：预检说的是「这个目录里哪些免费」，与勾选无关 */
    if (App.route === 'retrieve') {
      renderSelBar();
      renderPrecheck();
    }
  }

  /* 换目录才作废预检结果 */
  function invalidatePrecheck() {
    App.precheck = null;
    App.precheckState = 'idle';
    App.precheckMode = '';
    App.precheckScanned = 0;
    App.precheckTotal = 0;
    if (App.route === 'retrieve') {
      renderPrecheck();
      renderSelBar();
    }
  }

  function selectedStats() {
    var folders = 0;
    var localBytes = 0;
    App.sel.forEach(function (v) {
      localBytes += Number(v.size) || 0;   /* 文件夹用 123 给的目录大小，原样不累加子项 */
      if (Number(v.type) === 1) folders++;
    });
    return { count: App.sel.size, folders: folders, files: App.sel.size - folders, localBytes: localBytes };
  }

  function estReady() {
    return !!(App.est && App.est.scanning !== true && typeof App.est.totalBytes === 'number');
  }
  function bytesKnown(st) {
    if (estReady()) return true;
    return st.folders === 0 && st.count > 0;   /* 只选文件时本地求和就是精确值 */
  }
  function needBytes(st) {
    if (estReady()) return Number(App.est.totalBytes) || 0;
    return st.localBytes;
  }

  function shortPath(p) {
    if (!p) return '选择目录';
    if (p.length <= 42) return p;
    return p.slice(0, 18) + '…' + p.slice(-20);
  }

  function renderSelBar() {
    var st = selectedStats();
    var known = bytesKnown(st);
    var need = known ? needBytes(st) : 0;
    var running = App.estState === 'running';
    var fileCount = estReady() && typeof App.est.fileCount === 'number' ? Number(App.est.fileCount) || 0 : st.files;

    /* 「0 个文件 · 1 个文件夹」读起来别扭，按实际有值的部分拼 */
    var countText = '';
    if (fileCount > 0) countText = '已选 ' + fmtNum(fileCount) + ' 个文件';
    if (st.folders > 0) countText += (countText ? ' · ' : '已选 ') + fmtNum(st.folders) + ' 个文件夹';
    if (!countText) countText = '已选 0 项';
    setText('#sel-count', countText);

    var bEl = $('#sel-bytes');
    if (bEl) {
      if (running) { bEl.textContent = '统计中'; bEl.className = 'ab-bytes is-muted'; }
      else if (st.count === 0) { bEl.textContent = '0 B'; bEl.className = 'ab-bytes is-muted'; }
      else if (known) { bEl.textContent = fmtBytes(need); bEl.className = 'ab-bytes'; }
      else { bEl.textContent = '体积待确认'; bEl.className = 'ab-bytes is-muted'; }
    }

    var prog = $('#sel-prog');
    if (prog) {
      if (running) {
        prog.classList.remove('is-hidden');
        var bar = prog.querySelector('i');
        var total = App.scan && App.scan.total ? App.scan.total : 0;
        var done = App.scan ? App.scan.done : 0;
        if (bar) bar.style.width = (total > 0 ? Math.min(100, (done / total) * 100) : 8).toFixed(1) + '%';
      } else {
        prog.classList.add('is-hidden');
      }
    }

    setText('#sel-scan', running ? '' : (App.estState === 'error' ? (App.estError || '体积计算失败，可重试') : ''));

    /* 落盘位置：可点的一行，路径太长就中间省略 */
    var p = destPath();
    var pathEl = $('#dest-path');
    if (pathEl) pathEl.textContent = shortPath(p);
    var pick = $('#dest-pick');
    if (pick) pick.title = p ? ('保存到 ' + p + '（点击更换）') : '选择落盘位置';

    /* 空间结论：体积未知时绝不说「充足」 */
    var note = $('#space-note');
    if (note) {
      var txt = '正在检查落盘位置…';
      var cls = 'is-muted';
      if (!p) {
        txt = '还没有选择落盘位置，点上面那行选一个';
        cls = 'is-danger';
      } else if (App.space) {
        if (!App.space.ok) {
          txt = App.space.message || '落盘位置不可用';
          cls = 'is-danger';
        } else if (st.count === 0) {
          txt = '可用 ' + fmtBytes(App.space.freeBytes);
        } else if (!known) {
          txt = '空间待确认 · 可用 ' + fmtBytes(App.space.freeBytes);
        } else if (App.space.freeBytes >= need) {
          txt = '空间充足 · 需要 ' + fmtBytes(need) + '，可用 ' + fmtBytes(App.space.freeBytes);
          cls = 'is-ok';
        } else {
          txt = '空间不足 · 需要 ' + fmtBytes(need) + '，可用 ' + fmtBytes(App.space.freeBytes) +
            '，还缺 ' + fmtBytes(need - App.space.freeBytes);
          cls = 'is-danger';
        }
      }
      note.className = 'ab-note ' + cls;
      if (note.textContent !== txt) note.textContent = txt;
    }

    var calc = $('#calc-btn');
    if (calc) {
      calc.disabled = st.count === 0 || running;
      if (running) {
        var tot = App.scan && App.scan.total ? fmtNum(App.scan.total) : '';
        var dn = App.scan ? fmtNum(App.scan.done) : '0';
        calc.textContent = '计算中 ' + dn + (tot ? '/' + tot : '') + '…';
        calc.className = 'btn btn-ghost';
      } else if (known) {
        calc.textContent = '重新计算';
        calc.className = 'btn btn-ghost';
      } else {
        calc.textContent = App.estState === 'error' ? '重试计算' : '计算体积';
        calc.className = 'btn';
      }
    }

    var pcBtn = $('#precheck-btn');
    if (pcBtn) {
      var runningSel = App.precheckState === 'running' && App.precheckMode === 'selected';
      var busy = App.precheckState === 'running';
      pcBtn.disabled = st.count === 0 || busy;
      if (runningSel) {
        /* 选中预检是一次性请求，拿不到逐项进度，只报这次问了多少项，不编进度 */
        pcBtn.textContent = '预检中 ' + fmtNum(st.count) + ' 项…';
        pcBtn.className = 'btn btn-ghost';
      } else if (!busy && App.precheckState === 'done' && App.precheckMode === 'selected') {
        pcBtn.textContent = '重新预检';
        pcBtn.className = 'btn btn-ghost';
      } else {
        pcBtn.textContent = '预检';
        pcBtn.className = 'btn';
      }
    }

    /* 一键预检：不依赖勾选，按目录分页查全部；进度用后端 page.scanned / summary.total */
    var paBtn = $('#precheck-all-btn');
    if (paBtn) {
      var runningAll = App.precheckState === 'running' && App.precheckMode === 'all';
      var busy2 = App.precheckState === 'running';
      paBtn.disabled = busy2 || !Dir.items.length;
      if (runningAll) {
        var tot = App.precheckTotal ? fmtNum(App.precheckTotal) : '';
        var done = App.precheckScanned ? fmtNum(App.precheckScanned) : '0';
        paBtn.textContent = '预检中 ' + done + (tot ? '/' + tot : '') + '…';
        paBtn.className = 'btn btn-ghost';
      } else if (!busy2 && App.precheck && App.precheck.mode === 'all' && App.precheck.complete) {
        paBtn.textContent = '重新预检全部';
        paBtn.className = 'btn btn-ghost';
      } else {
        paBtn.textContent = '一键预检';
        paBtn.className = 'btn btn-ghost';
      }
    }

    /* 全选可免费：预检完成后才出现，没有可免费的就禁用并说明 */
    var freeBtn = $('#free-btn');
    if (freeBtn) {
      var r = App.precheck;
      var done = App.precheckState === 'done' && r && r.complete && r.parentId === Dir.parentId;
      var freeCount = done ? (Number((r.summary || {}).freeCount) || 0) : 0;
      if (done) {
        freeBtn.hidden = false;
        freeBtn.disabled = freeCount === 0;
        freeBtn.textContent = freeCount > 0 ? ('全选可免费 ' + fmtNum(freeCount)) : '全选可免费';
        freeBtn.title = freeCount > 0 ? ('把预检里 ' + fmtNum(freeCount) + ' 个免费条目全部勾上') : '没有可免费取回的条目';
        freeBtn.className = 'btn btn-ghost';
      } else {
        freeBtn.hidden = true;
        freeBtn.disabled = true;
      }
    }

    var start = $('#start-btn');
    if (start) {
      /* 体积统计进行中不许建任务：后端此时会返回 409，与其让人点了才吃报错，不如直接拦住 */
      var ready = st.count > 0 && !running && App.space && App.space.ok && (!known || App.space.freeBytes >= need);
      start.disabled = !ready;
      start.textContent = '开始取回';
      start.title = running ? '体积统计中，请等统计完成再开始取回' : '';
    }

    /* 体积未知时给一句提醒，但不拦：后端 409 DISK_FULL 会兜底，拦住反而像卡死 */
    var warn = $('#vol-warn');
    if (warn) {
      if (st.count > 0 && !known && !running && App.space && App.space.ok) {
        warn.textContent = '未计算体积，若空间不足会整体失败';
        warn.hidden = false;
      } else {
        warn.hidden = true;
      }
    }
  }

  function checkDestSpace() {
    var p = destPath();
    if (!p) {
      App.space = null;
      renderSelBar();
      return Promise.resolve();
    }
    return api.fsCheck(p).then(function (r) {
      App.space = { ok: !!r.ok, freeBytes: Number(r.freeBytes) || 0, message: r.message || '' };
    }).catch(function (err) {
      App.space = { ok: false, freeBytes: 0, message: (err && err.message) || '无法检查目标目录' };
    }).then(function () {
      if (App.route === 'retrieve') renderSelBar();
    });
  }

  /* 显式计算体积：递归扫描被 123 限速拖慢时，进度只能来自 scan-progress */
  function startEstimate() {
    if (!App.sel.size || App.estState === 'running') return;
    App.estState = 'running';
    App.est = null;
    App.scan = { done: 0, total: 0 };
    renderSelBar();

    api.estimate(selFiles(), App.selParent || Dir.parentId).then(function (r) {
      App.est = r;
      if (r.scanning) {
        startScanPoll();
      } else {
        App.estState = 'ready';
        stopScanPoll();
      }
      if (App.route === 'retrieve') renderSelBar();
    }).catch(function () {
      App.estState = 'error';
      stopScanPoll();
      if (App.route === 'retrieve') renderSelBar();
    });
  }

  function startScanPoll() {
    if (App.scanTimer) return;
    App.scanTimer = setInterval(function () {
      api.scanProgress().then(function (p) {
        App.scan = { done: Number(p.done) || 0, total: Number(p.total) || 0 };
        if (App.route === 'retrieve') renderSelBar();
        if (p.finished) {
          stopScanPoll();
          if (p.error) {
            App.estState = 'error';
            App.estError = p.error;
            if (App.route === 'retrieve') renderSelBar();
            return;
          }
          /* 后端把最终结果一起带回来时直接用，不必再请求一次 */
          if (p.result && typeof p.result.totalBytes === 'number') {
            App.est = p.result;
            App.estState = 'ready';
            App.estError = '';
            if (App.route === 'retrieve') renderSelBar();
            return;
          }
          api.estimate(selFiles(), App.selParent || Dir.parentId).then(function (r) {
            App.est = r;
            App.estState = 'ready';
            if (App.route === 'retrieve') renderSelBar();
          }).catch(function () {
            App.estState = 'error';
            if (App.route === 'retrieve') renderSelBar();
          });
        }
      }).catch(function () { stopScanPoll(); });
    }, 800);
  }
  function stopScanPoll() {
    if (App.scanTimer) { clearInterval(App.scanTimer); App.scanTimer = null; }
  }

  /* ---------------- 预检（建任务前问后端能免费几项） ---------------- */
  function startPrecheck() {
    if (!App.sel.size || App.precheckState === 'running') return;
    var files = selFiles();
    var parentId = Dir.parentId;
    App.precheckState = 'running';
    App.precheckMode = 'selected';
    App.precheck = null;
    renderSelBar();
    renderPrecheck();

    api.precheck({ files: files, parentId: parentId || '0' }).then(function (r) {
      App.precheck = r || {};
      App.precheck.mode = 'selected';
      App.precheck.parentId = parentId;
      App.precheck.complete = true;
      App.precheckState = 'done';
      if (App.route === 'retrieve') {
        renderSelBar();
        renderPrecheck();
        renderDirList();
        renderFileTable();
      }
    }).catch(function () {
      /* TOO_MANY_TO_CHECK 等由 request() 统一把后端 message toast 出来 */
      App.precheckState = 'error';
      App.precheck = null;
      if (App.route === 'retrieve') {
        renderSelBar();
        renderPrecheck();
      }
    });
  }

  /* 一键预检：不依赖勾选，把当前目录全部条目分页查一遍。
     summary.total 是该目录总条目数，freeCount/blockedCount 只统计本页，所以必须自己累加。 */
  var PRECHECK_PAGE = 200;
  function startPrecheckAll() {
    if (App.precheckState === 'running') return;
    var parentId = Dir.parentId;
    var acc = {
      mode: 'all', parentId: parentId, available: true, isIdleFreeTime: false, balance: null,
      items: [], complete: false,
      summary: { total: 0, freeCount: 0, blockedCount: 0, needPayTotal: 0, unknownCount: 0 },
      scanned: 0, total: 0
    };
    App.precheckState = 'running';
    App.precheckMode = 'all';
    App.precheck = acc;
    App.precheckScanned = 0;
    App.precheckTotal = 0;
    renderSelBar();
    renderPrecheck();

    var offset = 0;
    var pages = 0;

    function step() {
      pages++;
      return api.precheck({
        parentId: parentId || '0',
        precheckAll: true,
        limit: PRECHECK_PAGE,
        offset: offset
      }).then(function (r) {
        if (!r || r.available === false) throw new ApiError('PRECHECK_UNAVAILABLE', (r && r.message) || '预检不可用');
        var s = r.summary || {};
        var page = r.page || {};
        acc.isIdleFreeTime = r.isIdleFreeTime === true;
        if (r.balance !== undefined) acc.balance = r.balance;
        acc.summary.total = Number(s.total) || Number(page.scanned) || acc.summary.total;
        acc.summary.freeCount += Number(s.freeCount) || 0;
        acc.summary.blockedCount += Number(s.blockedCount) || 0;
        acc.summary.needPayTotal += Number(s.needPayTotal) || 0;
        acc.summary.unknownCount += Number(s.unknownCount) || 0;
        (r.items || []).forEach(function (it) { acc.items.push(it); });
        acc.total = Number(s.total) || Number(page.scanned) || 0;
        acc.scanned = Number(page.scanned) || (acc.summary.freeCount + acc.summary.blockedCount + acc.summary.unknownCount);
        App.precheckScanned = acc.scanned;
        App.precheckTotal = acc.total;
        App.precheck = acc;
        if (App.route === 'retrieve') { renderSelBar(); renderPrecheck(); }

        if (page.hasMore && pages < 60) {
          offset += PRECHECK_PAGE;
          return step();
        }
        acc.complete = true;
        return null;
      });
    }

    step().then(function () {
      acc.complete = true;
      App.precheckState = 'done';
      if (App.route === 'retrieve') {
        renderSelBar();
        renderPrecheck();
        renderDirList();
        renderFileTable();
      }
    }).catch(function (err) {
      /* 中途失败：保留已拿到的部分，提示可再点一次（错误本身已由 request/toast 呈现） */
      acc.complete = false;
      acc.failed = true;
      acc.failMessage = (err && err.message) || '预检失败';
      App.precheck = acc;
      App.precheckState = 'done';
      if (App.route === 'retrieve') {
        renderSelBar();
        renderPrecheck();
        renderDirList();
        renderFileTable();
      }
    });
  }

  /* 预检栏一直显示：没有结论就写「还没有预检」，不隐藏整栏 */
  function renderPrecheck() {
    renderPrecheckText();
    /* 单行省略，完整内容挂 title */
    var line = $('#pc-line');
    var sub = $('#pc-sub');
    if (line) line.title = line.textContent || '';
    if (sub) sub.title = sub.textContent || '';
  }

  function renderPrecheckText() {
    var box = $('#precheck');
    if (!box) return;
    var line = $('#pc-line');
    var sub = $('#pc-sub');
    if (!line || !sub) return;
    var r = App.precheck;

    function idleLine(txt) {
      line.className = 'pbar-line is-muted';
      line.textContent = txt;
      line.title = txt;
      sub.textContent = '';
      sub.title = '';
    }

    /* 换了目录就作废：别的目录的结论不能带过来；预检栏本身一直显示，只是写「还没有预检」 */
    if (!r || (r.parentId !== undefined && r.parentId !== Dir.parentId)) {
      idleLine('还没有预检');
      return;
    }

    var st = selectedStats();

    if (r.available === false) {
      line.className = 'pbar-line is-muted';
      line.textContent = '预检不可用：暂时查不到流量信息，稍后再试';
      line.title = line.textContent;
      sub.textContent = '';
      sub.title = '';
      return;
    }

    var s = r.summary || {};
    var idle = r.isIdleFreeTime === true;
    var free = Number(s.freeCount) || 0;
    var blocked = Number(s.blockedCount) || 0;
    var pay = Number(s.needPayTotal) || 0;
    if (!pay) {
      (r.items || []).forEach(function (it) { pay += Number(it.needPay) || 0; });
    }
    if (!pay && r.mode !== 'all') pay = st.localBytes;
    var balTxt = (r.balance === null || r.balance === undefined) ? '余额未知' : fmtBytes(r.balance);

    if (r.mode === 'all') {
      var scanned = Number(r.scanned) || 0;
      var total = Number(s.total) || Number(r.total) || scanned;
      var head = '共 ' + fmtNum(total) + ' 项';
      /* 还在翻页时只报进度，别把第一页的累加当成最终结论 */
      if (!r.complete && !r.failed) {
        line.className = 'pbar-line is-muted';
        line.textContent = total > 0
          ? ('预检中 ' + fmtNum(scanned) + '/' + fmtNum(total) + '…')
          : '预检中…';
        sub.textContent = '已查到 免费 ' + fmtNum(free) + ' 项 · 扣流量 ' + fmtNum(blocked) + ' 项，继续翻页中';
        return;
      }
      if (idle) {
        line.className = 'pbar-line' + (blocked > 0 ? ' is-warn' : ' is-ok');
        line.textContent = head + '：可免费取回 ' + fmtNum(free) + ' 项 · 需扣流量 ' + fmtNum(blocked) +
          ' 项（共 ' + fmtBytes(pay) + '）· 当前余额 ' + balTxt;
        sub.textContent = free > 0
          ? '免费的是「本人首次上传」的文件，闲时下载不扣自用流量。'
          : '这些都不是本人首传（转存或他人先传），闲时下载仍会扣自用流量。';
      } else {
        line.className = 'pbar-line is-muted';
        line.textContent = head + '：现在不在闲时，全部都会计费（共 ' + fmtBytes(pay) + '）· 当前余额 ' + balTxt;
        sub.textContent = '现在不在闲时，全部都会计费。等到 02:00 再预检，才能看出哪些是你自己首传的免费文件。';
      }
      if (!r.complete && r.failed) {
        sub.textContent = '预检了 ' + fmtNum(scanned) + '/' + fmtNum(total) + '，后面的失败了，可再点一次';
      }
      return;
    }

    if (idle) {
      line.className = 'pbar-line' + (blocked > 0 ? ' is-warn' : ' is-ok');
      line.textContent = '可免费取回 ' + fmtNum(free) + ' 项 · 需扣流量 ' + fmtNum(blocked) +
        ' 项（共 ' + fmtBytes(pay) + '）· 当前余额 ' + balTxt;
      sub.textContent = free > 0
        ? '免费的是「本人首次上传」的文件，闲时下载不扣自用流量。'
        : '这些都不是本人首传（转存或他人先传），闲时下载仍会扣自用流量。';
    } else {
      /* 非闲时只是「现在要扣流量」，不是「永远取不回」，别做成绝对判断 */
      line.className = 'pbar-line is-muted';
      line.textContent = '现在不在闲时，全部需扣流量（共 ' + fmtBytes(pay) + '）· 当前余额 ' + balTxt;
      sub.textContent = '等到 02:00 后再预检，才能看出哪些是你自己首传的免费文件';
    }
  }

  /* 预检结果索引：只有「当前目录 + 处在闲时」才给行加标签，非闲时标了就是误导 */
  function precheckIndex() {
    var r = App.precheck;
    if (!r || r.parentId !== Dir.parentId || r.isIdleFreeTime !== true) return null;
    var map = {};
    (r.items || []).forEach(function (it) {
      if (it && it.fileId !== undefined) map[String(it.fileId)] = it;
    });
    return map;
  }

  function precheckTag(fileId) {
    var map = precheckIndex();
    if (!map) return '';
    var it = map[String(fileId)];
    if (!it || it.isBlocked === null || it.isBlocked === undefined) {
      return '<span class="chip chip-neutral chip-xs">未知</span>';
    }
    if (it.free === true) return '<span class="chip chip-ok chip-xs">免费</span>';
    if (it.free === false) return '<span class="chip chip-neutral chip-xs">扣流量</span>';
    return '';
  }

  /* 全选可免费：只拿预检里 free===true 的条目，累加进现有选择 */
  function selectFree() {
    var r = App.precheck;
    if (!r || !r.items || !r.items.length) return;
    var added = 0;
    r.items.forEach(function (it) {
      if (!it || it.free !== true) return;
      var key = String(it.fileId);
      if (App.sel.has(key)) return;
      var orig = null;
      Dir.items.forEach(function (d) { if (!orig && String(d.fileId) === key) orig = d; });
      if (!orig) {
        orig = { fileId: it.fileId, name: it.name, size: it.size, type: 0, etag: '', s3KeyFlag: '' };
      }
      App.sel.set(key, orig);
      added++;
    });
    if (!added) {
      toast('warn', '没有可免费取回的条目');
      return;
    }
    if (!App.selParent) App.selParent = Dir.parentId;
    renderDirList();
    renderFileTable();
    invalidateEstimate();      /* 勾选变了只作废体积，预检结果保留 */
    toast('ok', '已选中 ' + fmtNum(added) + ' 个可免费取回的条目');
  }

  function enterDir(id, name) {
    Dir.stack.push({ id: String(id), name: name || '目录' });
    Dir.parentId = String(id);
    Dir.page = 1;
    Dir.next = '-1';
    invalidatePrecheck();
    loadFiles(false);
  }
  function dirUp() {
    if (Dir.stack.length <= 1) return;
    Dir.stack.pop();
    var top = Dir.stack[Dir.stack.length - 1];
    Dir.parentId = String(top.id);
    Dir.page = 1;
    invalidatePrecheck();
    loadFiles(false);
  }
  function jumpCrumb(index) {
    if (!isFinite(index) || index < 0 || index >= Dir.stack.length - 1) return;
    Dir.stack = Dir.stack.slice(0, index + 1);
    Dir.parentId = String(Dir.stack[Dir.stack.length - 1].id);
    Dir.page = 1;
    invalidatePrecheck();
    loadFiles(false);
  }

  function startRetrieve(btn) {
    var files = selFiles();
    if (!files.length) return;
    var dest = destPath();
    if (!dest) {
      toast('warn', '还没有选择落盘位置', '点底部条上的路径选一个可写目录');
      return;
    }
    var st = selectedStats();
    var known = bytesKnown(st);
    var need = known ? needBytes(st) : 0;
    if (known && App.space && App.space.ok && need > 0 && App.space.freeBytes < need) {
      toast('danger', '落盘位置空间不足',
        '需要 ' + fmtBytes(need) + '，可用 ' + fmtBytes(App.space.freeBytes) +
        '，还缺 ' + fmtBytes(need - App.space.freeBytes));
      return;
    }
    var label = btn ? btn.textContent : '';
    if (btn) { btn.disabled = true; btn.textContent = '正在创建任务…'; }

    api.createTasks(files, App.selParent || Dir.parentId, dest, App.settings ? !!App.settings.preserveStructure : true)
      .then(function (r) {
        var created = Number(r.created) || 0;
        var skipped = Number(r.skipped) || 0;
        /* created=0 说明选中的条目后端一个都没认出来，按失败处理，别显示「已创建 0 个」 */
        if (created === 0) {
          if (btn) { btn.disabled = false; btn.textContent = label || '开始取回'; }
          toast('danger', '没有创建任何任务', '选中的 ' + fmtNum(files.length) + ' 个条目未被识别（跳过 ' +
            fmtNum(skipped) + ' 个），刷新目录后重新选择试试');
          return;
        }
        toast('ok', '已创建 ' + fmtNum(created) + ' 个任务',
          skipped > 0 ? '跳过 ' + fmtNum(skipped) + ' 个（空目录或不可识别）' : '队列会在闲时自动开始');
        App.sel.clear();
        App.selParent = '';
        App.est = null;
        App.estState = 'idle';
        App.scan = null;
        stopScanPoll();
        location.hash = '#/tasks';
      })
      .catch(function (err) {
        if (btn) { btn.disabled = false; btn.textContent = label || '开始取回'; }
        /* 契约：空间不足返回 409 + DISK_FULL，不创建任务，hint 里带「需要 X 可用 Y」 */
        if (err && err.code === 'DISK_FULL') {
          var note = $('#space-note');
          if (note) {
            note.className = 'ab-note is-danger';
            note.textContent = err.hint || err.message || '目标盘空间不足';
          }
        }
      });
  }

  /* =========================================================
     8. 任务
     ========================================================= */
  function taskFilterChips() {
    var list = [['all', '全部'], ['active', '进行中'], ['failed', '失败'], ['done', '已完成']];
    return list.map(function (x) {
      return '<button class="chip-btn' + (App.taskFilter === x[0] ? ' is-active' : '') + '" type="button" data-act="task-filter" data-filter="' + x[0] + '">' + x[1] + '</button>';
    }).join('');
  }

  function tasksShell() {
    return '<div class="page">' +
      '<div class="page-head">' +
        '<div><h1>任务</h1><p class="sub">下载、校验与失败重试</p></div>' +
        '<div class="head-actions">' +
          '<button class="btn btn-ghost" type="button" data-act="clear-all">' + ico('trash') + ' 清空所有</button>' +
          '<button class="btn btn-ghost" type="button" data-act="tasks-refresh">' + ico('refresh') + ' 刷新</button>' +
          '<button class="btn btn-ghost" type="button" data-act="clear-done">' + ico('trash') + ' 清空已完成</button>' +
        '</div>' +
      '</div>' +
      '<div class="summary-bar" id="task-summary"></div>' +
      '<div class="filters" id="task-filters">' + taskFilterChips() + '</div>' +
      '<div class="tasklist" id="tasklist"></div>' +
    '</div>';
  }

  function enterTasks() {
    $('#view').innerHTML = tasksShell();
    return loadTasks(false).then(function () {
      if (App.route !== 'tasks') return;
      App.pageTimer = setInterval(function () { loadTasks(true); }, 2000);
    });
  }

  function loadTasks(silent) {
    return api.tasks().then(function (d) {
      Tasks.items = Array.isArray(d.items) ? d.items : [];
      Tasks.summary = d.summary || { waiting: 0, downloading: 0, done: 0, failed: 0 };
      Tasks.error = '';
    }).catch(function (err) {
      Tasks.error = (err && err.message) || '读取任务失败';
    }).then(function () {
      if (App.route !== 'tasks') return;
      patchTaskSummary();
      renderTaskList();
      paintFilters();
    });
  }

  function patchTaskSummary() {
    var s = Tasks.summary || {};
    var box = $('#task-summary');
    if (!box) return;
    var speed = Tasks.speed || Number((App.status && App.status.queue && App.status.queue.speedBps) || 0);
    box.innerHTML =
      '<span class="sb-item"><i class="dot dot-warn"></i>等待 <b>' + fmtNum(s.waiting) + '</b></span>' +
      '<span class="sb-item"><i class="dot dot-acc"></i>下载中 <b>' + fmtNum(s.downloading) + '</b></span>' +
      '<span class="sb-item"><i class="dot dot-idle"></i>完成 <b>' + fmtNum(s.done) + '</b></span>' +
      '<span class="sb-item"><i class="dot dot-danger"></i>失败 <b>' + fmtNum(s.failed) + '</b></span>' +
      '<span class="sb-spacer"></span>' +
      '<span class="sb-item">总速度 <b>' + fmtSpeed(speed) + '</b></span>';
  }

  function paintFilters() {
    $$('#task-filters .chip-btn').forEach(function (b) {
      b.classList.toggle('is-active', b.getAttribute('data-filter') === App.taskFilter);
    });
  }

  var ACTIVE_STATES = ['downloading', 'verifying', 'waiting', 'waiting_window', 'paused'];
  function visibleTasks() {
    var f = App.taskFilter;
    if (f === 'active') return Tasks.items.filter(function (t) { return ACTIVE_STATES.indexOf(t.status) >= 0; });
    if (f === 'failed') return Tasks.items.filter(function (t) { return t.status === 'failed'; });
    if (f === 'done') return Tasks.items.filter(function (t) { return t.status === 'done' || t.status === 'skipped'; });
    return Tasks.items;
  }

  function taskActionHtml(t, pausedHere) {
    var id = esc(t.id);
    function b(act, label, iconName, cls) {
      return '<button class="btn btn-xs ' + (cls || '') + '" type="button" data-act="task-' + act + '" data-id="' + id + '">' + ico(iconName) + label + '</button>';
    }
    if (pausedHere) return b('resume', '继续', 'play') + b('skip', '跳过', 'skip');
    /* 不在免费范围：不是失败，给「仍要下载（扣流量）」而不是「重试」——重试还会照原样失败 */
    if (t.errorCode === 'NOT_ELIGIBLE' || t.status === 'not_eligible') {
      return b('paid-retry', '仍要下载（扣流量）', 'cloud-download') + b('skip', '跳过', 'skip');
    }
    switch (t.status) {
      case 'downloading':
      case 'verifying':
        return b('pause', '暂停', 'pause');
      case 'waiting':
      case 'waiting_window':
        return b('pause', '暂停', 'pause') + b('skip', '跳过', 'skip');
      case 'paused':
        return b('resume', '继续', 'play') + b('skip', '跳过', 'skip');
      case 'failed':
        return b('retry', '重试', 'retry') + b('skip', '跳过', 'skip');
      case 'skipped':
        return b('retry', '重试', 'retry');
      default:
        return '';
    }
  }

  function taskRow(t) {
    var pausedHere = App.paused.has(String(t.id));
    /* 后端把「免费时段内仍被 5113 拒绝」标成 failed + errorCode=NOT_ELIGIBLE：
       它不是坏了，是 123 不给免费，所以用 warn 色和「不在免费范围」，不用红色失败标签 */
    var notEligible = t.errorCode === 'NOT_ELIGIBLE' || t.status === 'not_eligible';
    var st = pausedHere
      ? { label: '已暂停', kind: 'warn', bar: 'warn' }
      : (notEligible
          ? { label: '不在免费范围', kind: 'warn', bar: 'warn' }
          : (taskStateMeta(t.status) || { label: t.status || '未知', kind: 'neutral', bar: 'neutral' }));
    var size = Number(t.size) || 0;
    var done = Number(t.doneBytes) || 0;
    var pct = size > 0 ? Math.min(100, (done / size) * 100) : (t.status === 'done' ? 100 : 0);
    var barCls = st.bar ? ' class="bar-' + st.bar + '"' : '';
    var attempts = Number(t.attempts) || 0;
    /* 契约没有单任务速度字段，拿不到就不显示，避免一排「—」 */
    var speedTxt = (t.speedBps !== undefined && t.speedBps !== null && t.speedBps !== '') ? fmtSpeed(t.speedBps) : '';
    /* 错误文案以后端给的为准；只有后端没给时才补一句默认说明 */
    var errTxt = t.error || (notEligible
      ? '该文件不是本人首次上传，闲时也扣自用流量'
      : '');
    var errCls = notEligible ? 'is-warn' : 'is-danger';

    return '<div class="trow">' +
      '<div class="trow-main">' +
        '<div class="tname"><b>' + esc(t.name || '（未命名）') + '</b>' +
          '<span class="chip chip-' + st.kind + '">' + esc(st.label) + '</span>' +
          (attempts > 1 ? '<span class="retry-tag">第 ' + fmtNum(attempts) + ' 次</span>' : '') +
        '</div>' +
        '<div class="bar bar-sm"><i' + barCls + ' style="width:' + pct.toFixed(1) + '%"></i></div>' +
        '<div class="tmeta">' +
          '<span>' + fmtBytes(done) + ' / ' + fmtBytes(size) + '</span>' +
          (speedTxt ? '<span>' + speedTxt + '</span>' : '') +
          '<span>' + fmtTime(t.updatedAt) + '</span>' +
          (errTxt ? '<span class="' + errCls + '">' + esc(errTxt) + '</span>' : '') +
        '</div>' +
      '</div>' +
      '<div class="trow-actions">' + taskActionHtml(t, pausedHere) + '</div>' +
    '</div>';
  }

  function renderTaskList() {
    var box = $('#tasklist');
    if (!box) return;
    if (Tasks.error && !Tasks.items.length) {
      box.innerHTML = '<div class="empty-state">' + ico('alert') + '<p>' + esc(Tasks.error) + '</p>' +
        '<button class="btn" type="button" data-act="tasks-refresh">重试</button></div>';
      return;
    }
    if (!Tasks.items.length) {
      box.innerHTML = '<div class="empty-state">' + ico('list') + '<p>还没有任务</p>' +
        '<a class="btn btn-primary" href="#/retrieve">去勾选文件</a></div>';
      return;
    }
    var list = visibleTasks();
    if (!list.length) {
      box.innerHTML = '<div class="empty-state"><p>这个筛选下没有任务</p></div>';
      return;
    }
    box.innerHTML = list.map(taskRow).join('');
  }

  function taskActionHandler(action) {
    var LABEL = { pause: '已暂停', resume: '已继续', retry: '已提交重试', skip: '已跳过' };
    return function (el) {
      var id = el.getAttribute('data-id');
      if (!id) return;
      el.disabled = true;
      api.taskAction(id, action).then(function () {
        if (action === 'pause') App.paused.add(String(id));
        if (action === 'resume' || action === 'retry') App.paused.delete(String(id));
        if (action === 'skip') App.paused.delete(String(id));
        toast('ok', LABEL[action] || '已提交');
        loadTasks(true);
      }).catch(function () { el.disabled = false; });
    };
  }

  /* 扣流量继续下载：不可逆的花钱行为，必须二次确认，且不写任何营销话术 */
  function findTask(id) {
    var hit = null;
    Tasks.items.forEach(function (t) { if (!hit && String(t.id) === String(id)) hit = t; });
    return hit;
  }

  /* 取 needPay：优先任务自带的，其次目录预检结果；都没有就单独查一次，绝不拿 size 冒充 */
  function knownNeedPay(t) {
    if (t.needPay !== undefined && t.needPay !== null && isFinite(Number(t.needPay))) return Number(t.needPay);
    if (App.precheck && App.precheck.items) {
      var hit = null;
      App.precheck.items.forEach(function (it) {
        if (hit === null && String(it.fileId) === String(t.fileId) && it.needPay !== undefined && it.needPay !== null) {
          hit = Number(it.needPay);
        }
      });
      if (hit !== null && isFinite(hit)) return hit;
    }
    return null;
  }

  function paidRetryClick(el) {
    var t = findTask(el.getAttribute('data-id'));
    if (!t) return;
    var need = knownNeedPay(t);
    if (need !== null) { showPaidModal(t, need); return; }

    /* 没有 needPay 就先对这一个文件预检，拿到数字再弹窗（多 200ms，但数字是真的） */
    var old = el.textContent;
    el.disabled = true;
    el.textContent = '查询流量…';
    api.precheck({
      files: [{ fileId: t.fileId, name: t.name, size: t.size, type: 0, etag: t.etag || '', s3KeyFlag: t.s3KeyFlag || '' }],
      parentId: '0'
    }).then(function (r) {
      var np = null;
      if (r && Array.isArray(r.items) && r.items.length) np = Number(r.items[0].needPay);
      if ((np === null || !isFinite(np)) && r && r.summary) np = Number(r.summary.needPayTotal);
      showPaidModal(t, (np !== null && isFinite(np)) ? np : null);
    }).catch(function () {
      showPaidModal(t, null);
    }).then(function () {
      if (el.isConnected) { el.disabled = false; el.textContent = old; }
    });
  }

  function showPaidModal(t, needPay) {
    if (!t) return;
    var bal = null;
    if (App.traffic && App.traffic.available !== false && App.traffic.balance !== null && App.traffic.balance !== undefined) {
      bal = Number(App.traffic.balance);
    } else if (App.precheck && App.precheck.balance !== null && App.precheck.balance !== undefined) {
      bal = Number(App.precheck.balance);
    }

    var needLine = (needPay !== null && needPay !== undefined)
      ? '这个文件需要约 ' + fmtBytes(needPay) + ' 自用下载流量（数字来自 123 的预检，取自 needPay）'
      : '这个文件需要自用下载流量，具体数额暂未确认（预检结果里没有这个文件）';
    var balLine = '你当前余额 ' + (bal !== null ? fmtBytes(bal) : '未知');

    var m = openModal(
      '<div class="modal" role="dialog" aria-modal="true" aria-labelledby="paid-title">' +
        '<div class="modal-head"><h2 id="paid-title">用 123 云盘的自用下载流量取回这个文件？</h2>' +
          '<button class="btn-icon" type="button" data-act="modal-close" aria-label="关闭">' + ico('x') + '</button></div>' +
        '<div class="modal-body">' +
          '<ul class="paid-list">' +
            '<li>' + esc(needLine) + '</li>' +
            '<li id="paid-balance">' + esc(balLine) + '</li>' +
          '</ul>' +
          '<p class="paid-warn">流量由 123 云盘官方扣减和计费。本工具不提供流量、不代为购买、不从中获利，只负责把你的私人文件取回本地。</p>' +
          '<p class="paid-note">余额不足时下载会失败。如需补充流量，请前往 123 云盘官网「商品中心」购买 —— 那是 123 官方的页面，与本工具无关。</p>' +
          '<p class="paid-note">注意：123 未公开「确认扣流量后继续下载」的接口参数，本工具只能照常再请求一次。若 123 不接受，下载会失败并明确告诉你原因，不会静默重试。</p>' +
        '</div>' +
        '<div class="modal-foot modal-foot-end">' +
          '<button class="btn" type="button" data-act="modal-close">取消</button>' +
          '<button class="btn btn-primary" type="button" id="paid-ok">确认，用我的流量下载</button>' +
        '</div>' +
      '</div>'
    );

    var okBtn = m.root.querySelector('#paid-ok');
    if (okBtn) {
      okBtn.addEventListener('click', function () {
        m.close();
        api.taskAction(t.id, 'retry', { allowPaid: true }).then(function () {
          toast('ok', '已提交：使用自用流量下载');
          loadTasks(true);
        }).catch(function () {
          /* INSUFFICIENT_TRAFFIC 等由 request() 原样 toast 后端的 message，不加任何引导 */
        });
      });
    }

    /* 余额还没查过就补一次，拿到后只更新这一行的数字 */
    if (bal === null) {
      refreshTraffic().then(function () {
        var el = m.root.querySelector('#paid-balance');
        if (el && App.traffic && App.traffic.available !== false && App.traffic.balance !== null && App.traffic.balance !== undefined) {
          el.textContent = '你当前余额 ' + fmtBytes(Number(App.traffic.balance));
        }
      });
    }
  }

  function clearDone() {
    confirmDialog('清空已完成', '会把已完成和已跳过的任务从列表里移除，磁盘上的文件不受影响。', '清空').then(function (ok) {
      if (!ok) return;
      api.clearDone().then(function (r) {
        App.paused.clear();
        toast('ok', '已移除 ' + fmtNum(r.removed) + ' 个任务');
        loadTasks(true);
      }).catch(function () {});
    });
  }

  /* 清空所有任务：不可逆且会打断进行中的下载，必须二次确认，数字用当前汇总 */
  function clearAll() {
    var s = Tasks.summary || {};
    var waiting = Number(s.waiting) || 0;
    var downloading = Number(s.downloading) || 0;
    var done = Number(s.done) || 0;
    var failed = Number(s.failed) || 0;
    var total = waiting + downloading + done + failed;

    var m = openModal(
      '<div class="modal" role="dialog" aria-modal="true" aria-labelledby="clear-all-title">' +
        '<div class="modal-head"><h2 id="clear-all-title">清空所有任务？</h2>' +
          '<button class="btn-icon" type="button" data-act="modal-close" aria-label="关闭">' + ico('x') + '</button></div>' +
        '<div class="modal-body">' +
          '<ul class="confirm-list">' +
            '<li>共 ' + fmtNum(total) + ' 个任务：等待 ' + fmtNum(waiting) + '、下载中 ' + fmtNum(downloading) +
              '、完成 ' + fmtNum(done) + '、失败 ' + fmtNum(failed) + '</li>' +
            '<li>进行中的任务会被先停下</li>' +
            '<li>未完成的断点文件（.part / .meta）会被删除，下次要重新下载</li>' +
            '<li><b>已下载完成的文件会保留在你的落盘目录里，不会被删除</b></li>' +
          '</ul>' +
        '</div>' +
        '<div class="modal-foot modal-foot-end">' +
          '<button class="btn" type="button" data-act="modal-close">取消</button>' +
          '<button class="btn btn-danger" type="button" id="clear-all-ok">清空所有任务</button>' +
        '</div>' +
      '</div>'
    );

    var ok = m.root.querySelector('#clear-all-ok');
    if (ok) {
      ok.addEventListener('click', function () {
        m.close();
        api.clearAll().then(function (r) {
          App.paused.clear();
          toast('ok', '已清空 ' + fmtNum(r.removed) + ' 个任务，删除 ' + fmtNum(r.partsDeleted) + ' 个断点文件');
          loadTasks(false);
        }).catch(function () {});
      });
    }
  }

  /* 夜间自动取回：到点自己预检、自己把「免费」的文件下载掉。
     这是"无人值守"的那一半，所以设置项必须把会做什么、不做什么说清楚。 */
  function openAutoPick() {
    var st = App.autoPick || {};
    var on = st.enabled === true;
    var repeat = st.repeat !== false;
    var parent = st.parent || String(Dir.parentId || '0');
    var stack = Dir.stack || [];
    var dirName = stack.length ? stack[stack.length - 1].name : '云盘根目录';

    var m = openModal(
      '<div class="modal" role="dialog" aria-modal="true" aria-labelledby="autopick-title">' +
        '<div class="modal-head"><h2 id="autopick-title">夜间自动取回</h2>' +
          '<button class="btn-icon" type="button" data-act="modal-close" aria-label="关闭">' + ico('x') + '</button></div>' +
        '<div class="modal-body">' +
          '<p class="para">每天 <b>02:00</b> 闲时窗口开启时，自动预检 <b>' + esc(dirName) + '</b> 里的全部条目，' +
            '把「你自己首次上传」的文件自动建任务下载 —— 你不用守着。</p>' +
          '<ul class="confirm-list">' +
            '<li><b>只取免费的</b>：预检判定不在免费范围的文件一律不碰，不会扣你的流量</li>' +
            '<li><b>不会重复</b>：已下载完成的文件不会被重新下载</li>' +
            '<li><b>随时可停</b>：关掉开关立即停止（已在下载的文件不受影响）</li>' +
            '<li><b>只在闲时执行</b>：非闲时预检分不出哪些免费，所以不做无用的扫描</li>' +
          '</ul>' +
          '<div class="field" style="margin-top:var(--sp-3)">' +
            '<label class="lbl">目标目录</label>' +
            '<p class="field-note">' + esc(dirName) + '（在取回页切换目录可改变）</p>' +
          '</div>' +
          '<div class="field">' +
            '<label class="lbl">重复</label>' +
            '<label class="switch"><input type="checkbox" id="ap-repeat"' + (repeat ? ' checked' : '') +
              '><span class="track"></span><span class="switch-text" id="ap-repeat-label">' +
              (repeat ? '每天都自动取回' : '只自动取回一次') + '</span></label>' +
          '</div>' +
        '</div>' +
        '<div class="modal-foot modal-foot-end">' +
          '<button class="btn" type="button" data-act="modal-close">取消</button>' +
          '<button class="btn btn-primary" type="button" id="ap-ok">' +
            (on ? '保存设置' : '开启夜间自动取回') + '</button>' +
        '</div>' +
      '</div>'
    );

    var rep = m.root.querySelector('#ap-repeat');
    var repLabel = m.root.querySelector('#ap-repeat-label');
    if (rep) {
      rep.addEventListener('change', function () {
        repeat = rep.checked;
        if (repLabel) repLabel.textContent = repeat ? '每天都自动取回' : '只自动取回一次';
      });
    }
    var ok = m.root.querySelector('#ap-ok');
    if (ok) {
      ok.addEventListener('click', function () {
        m.close();
        api.setAutoPick({ enabled: !on, parent: parent, repeat: repeat }).then(function (r) {
          App.autoPick = r;
          toast('ok', on ? '已保存夜间自动取回设置' : '已开启夜间自动取回',
            on ? '' : '到 02:00 会自动预检并取回免费的文件');
          renderAutoPick();
          if (App.route === 'overview') renderOverview();
        }).catch(function () {});
      });
    }
  }

  /* 夜间自动取回的状态：概览页展示 + 预检栏按钮的标签。
     状态只有四种：未开启 / 等待下一个 02:00 / 正在执行 / 上次结果。 */
  function renderAutoPick() {
    var st = App.autoPick || {};
    var btn = $('#autopick-btn');
    if (btn) {
      var on = st.enabled === true;
      btn.className = 'btn ' + (on ? 'btn-ghost is-on' : 'btn-ghost');
      btn.textContent = on ? '夜间自动取回 · 已开' : '夜间自动取回';
      btn.title = on
        ? '已开启：到 02:00 自动预检并取回免费的文件（点击调整）'
        : '开启后，到 02:00 会自动预检并把能免费取回的文件下载掉';
    }
    var box = $('#autopick-box');
    if (!box) return;
    if (!st.enabled) {
      box.innerHTML = '<div class="ap-box"><div class="ap-box-head">' +
        '<h2>夜间自动取回</h2><span class="chip chip-neutral">未开启</span></div>' +
        '<p class="para">开启后，每天 02:00 自动预检指定目录，把「你自己首次上传」的文件自动下载掉，你不用守着。</p>' +
        '<button class="btn btn-ghost" type="button" data-act="auto-pick-open">去开启</button></div>';
      return;
    }
    var running = st.state === 'running';
    var r = st.result || null;
    var head = '<div class="ap-box-head"><h2>夜间自动取回</h2>';
    if (running) {
      head += '<span class="chip chip-warn">正在执行</span>';
    } else if (r) {
      head += '<span class="chip chip-ok">上次已完成</span>';
    } else {
      head += '<span class="chip chip-warn">等待中</span>';
    }
    head += '</div>';

    var body = '';
    if (running) {
      body = '<p class="para">正在预检并把能免费取回的文件加入队列，完成后这里会显示结果。</p>';
    } else if (r) {
      body = '<p class="para">上次共 ' + fmtNum(r.total) + ' 项：可免费取回 <b>' + fmtNum(r.freeCount) + '</b> 项，' +
        '需扣流量 ' + fmtNum(r.blockedCount) + ' 项，已自动加入取回队列 <b>' + fmtNum(r.tasksCreated) + '</b> 个' +
        (r.bytes ? '（' + fmtBytes(r.bytes) + '）' : '') + '。</p>';
      if (r.error) body += '<p class="para is-danger">' + esc(r.error) + '</p>';
    } else {
      var s = App.status || {};
      var w = s.window || {};
      var next = Number(w.nextStartInSec) || 0;
      body = '<p class="para">已开启，每天 02:00 自动执行一次。</p>';
      if (!w.inWindow && next > 0) {
        body += '<p class="para">距下次自动执行 <b>' + fmtDur(next) + '</b>（' + fmtTime(next) + '）。</p>';
      }
    }
    box.innerHTML = '<div class="ap-box">' + head + body +
      '<button class="btn btn-ghost" type="button" data-act="auto-pick-open">调整设置</button></div>';
  }

  /* 拉「夜间自动取回」的状态。失败时保持上一次的结果，不打断界面。 */
  function refreshAutoPick() {
    return api.autoPick().then(function (r) {
      App.autoPick = r;
      renderAutoPick();
    }).catch(function () { });
  }

  /* =========================================================
     9. 设置
     ========================================================= */
  function settingsPatch(extra) {
    var s = App.settings || {};
    var body = {};
    ['destPath', 'concurrency', 'preserveStructure', 'autoStart', 'verifyMd5'].forEach(function (k) {
      if (s[k] !== undefined) body[k] = s[k];
    });
    if (extra) Object.keys(extra).forEach(function (k) { body[k] = extra[k]; });
    return body;
  }
  function putSettings(extra) {
    return api.saveSettings(settingsPatch(extra)).then(function () {
      if (extra && App.settings) Object.keys(extra).forEach(function (k) { App.settings[k] = extra[k]; });
    });
  }

  function clockKvHtml(c) {
    c = c || {};
    return '<div class="kv"><span>上次同步</span><b>' +
        (typeof c.lastSyncAgo === 'number' ? fmtAgo(c.lastSyncAgo) : '—') + '</b></div>' +
      '<div class="kv"><span>时钟偏差</span><b>' + fmtOffset(c.offsetMs) + '</b></div>';
  }

  function toggleRow(field, label, on) {
    return '<label class="switch"><input type="checkbox" data-act="toggle-setting" data-field="' + field + '"' +
      (on ? ' checked' : '') + '><span class="track"></span><span class="switch-text">' + esc(label) + '</span></label>';
  }

  function renderSettings() {
    var s = App.settings || {};
    var c = (App.status && App.status.clock) || {};
    var acc = (App.status && App.status.account) || {};
    var sources = Array.isArray(c.sources) ? c.sources : [];
    var loggedIn = !!s.loggedIn;
    var concurrency = Number(s.concurrency) || 2;
    var v = App.version;

    var sourcesHtml = sources.length
      ? sources.map(function (src) {
          return '<div class="src"><i class="dot ' + (src.ok ? 'dot-ok' : 'dot-danger') + '"></i>' +
            '<span class="src-host">' + esc(src.host) + '</span>' +
            '<span class="src-rtt">' + (src.ok ? fmtNum(src.rttMs) + ' ms' : '不可用') + '</span></div>';
        }).join('')
      : '<p class="panel-empty">还没有校时记录</p>';

    var accountHtml = loggedIn
      ? '<div class="kv"><span>账号</span><b>' + esc(acc.nickname || '已登录') + '</b></div>' +
        '<div class="kv"><span>token</span><code>' + esc(s.tokenMasked || '—') + '</code></div>' +
        '<div class="btn-row">' +
          '<button class="btn" type="button" data-act="open-login">重新扫码</button>' +
          '<button class="btn btn-danger-ghost" type="button" data-act="logout">' + ico('log-out') + ' 退出登录</button>' +
        '</div>'
      : '<p class="panel-text">还没有登录。登录之后才能列出云盘里的文件。</p>' +
        '<div class="btn-row"><button class="btn btn-primary" type="button" data-act="open-login">' + ico('qr') + ' 扫码登录</button></div>';

    $('#view').innerHTML = '<div class="page">' +
      '<div class="page-head"><div><h1>设置</h1><p class="sub">改完自动保存，即时生效</p></div></div>' +
      '<div class="settings-grid">' +

        /* 校时 */
        '<section class="card">' +
          '<div class="card-head">' +
            '<div><h2>互联网校时</h2><p class="card-sub">决定闲时窗口的起止是否准确</p></div>' +
            '<span class="chip ' + (c.synced ? 'chip-ok' : 'chip-warn') + '">' + (c.synced ? '已校时' : '未校时') + '</span>' +
          '</div>' +
          '<div class="kv-list" id="clock-kv">' + clockKvHtml(c) + '</div>' +
          '<div class="sources">' + sourcesHtml + '</div>' +
          '<button class="btn btn-primary" type="button" data-act="sync-clock">' + ico('refresh') + ' 立即同步</button>' +
        '</section>' +

        /* 登录 */
        '<section class="card">' +
          '<div class="card-head">' +
            '<div><h2>登录状态</h2><p class="card-sub">123 云盘账号</p></div>' +
            '<span class="chip ' + (loggedIn ? 'chip-ok' : 'chip-neutral') + '">' + (loggedIn ? '已登录' : '未登录') + '</span>' +
          '</div>' +
          accountHtml +
        '</section>' +

        /* 落盘位置 */
        '<section class="card span2">' +
          '<div class="card-head"><div><h2>落盘位置</h2><p class="card-sub">文件最终保存到这台机器的哪个目录</p></div></div>' +
          '<div class="field">' +
            '<label class="lbl" for="dest-input">目标目录</label>' +
            '<div class="input-row">' +
              '<input id="dest-input" type="text" spellcheck="false" autocomplete="off" placeholder="例如 D:\\123取回" value="' + esc(s.destPath || '') + '" data-act="dest-input">' +
              '<button class="btn" type="button" data-act="choose-dest">' + ico('folder') + ' 选择位置</button>' +
              '<button class="btn" type="button" data-act="open-browser">应用内浏览…</button>' +
              '<button class="btn" type="button" data-act="check-path">检查</button>' +
            '</div>' +
            '<p class="field-note" id="path-note">—</p>' +
          '</div>' +
          (quickPathsHtml()
            ? '<div class="quick-row" id="quick-row">' + quickPathsHtml() + '</div>'
            : '<p class="field-note is-muted">系统没有返回常用位置，用「浏览…」选一个目录。</p>') +
        '</section>' +

        /* 并发 */
        '<section class="card">' +
          '<div class="card-head"><div><h2>并发下载</h2><p class="card-sub">受接口限流保护</p></div></div>' +
          '<div class="slider-row">' +
            '<input id="conc-input" type="range" min="1" max="4" step="1" value="' + concurrency + '" data-act="conc-input" aria-label="并发下载数">' +
            '<output class="slider-out" id="conc-out">' + concurrency + '</output>' +
          '</div>' +
          '<p class="field-note is-muted">建议 2。超过 2 路不会明显更快，反而更容易被风控临时拒绝。</p>' +
        '</section>' +

        /* 其它 */
        '<section class="card">' +
          '<div class="card-head"><div><h2>保存行为</h2><p class="card-sub">下次任务生效</p></div></div>' +
          toggleRow('preserveStructure', '保留云端目录结构', !!s.preserveStructure) +
          toggleRow('autoStart', '进入闲时自动开始', !!s.autoStart) +
          toggleRow('verifyMd5', '下载后校验 MD5', !!s.verifyMd5) +
        '</section>' +

        /* 关于 */
        '<section class="card span2">' +
          '<div class="card-head"><div><h2>关于</h2><p class="card-sub">版本与进程</p></div></div>' +
          '<div class="kv"><span>版本</span><b>' + (v ? esc(v.version) + ' · ' + esc(v.platform) + ' · ' + esc(v.build) : '—') + '</b></div>' +
          '<div class="kv"><span>闲时窗口</span><b>02:00 – 09:00</b></div>' +
          '<div class="btn-row"><button class="btn btn-danger-ghost" type="button" data-act="quit-app">' + ico('log-out') + ' 退出应用</button></div>' +
          '<p class="field-note is-muted">装成 fpk 包时进程由应用中心管理，这个按钮可能不可用。</p>' +
        '</section>' +

      '</div>' +
    '</div>';
  }

  function enterSettings() {
    $('#view').innerHTML = '<div class="page"><div class="page-head"><div><h1>设置</h1><p class="sub">改完自动保存，即时生效</p></div></div>' +
      '<div class="card"><div class="empty-state">' + ico('loader', 'spin') + '<p>正在读取设置…</p></div></div></div>';
    return loadSettings().then(function () {
      return Promise.all([
        App.version ? null : api.version().then(function (v) { App.version = v; }).catch(function () { App.version = null; }),
        loadFsMeta()
      ]);
    }).then(function () {
      if (App.route === 'settings') {
        renderSettings();
        checkSettingsPath();   /* 二次渲染会重置提示行，必须重新检查一次 */
      }
    });
  }

  function loadSettings() {
    return api.settings().then(function (s) {
      App.settings = s || {};
    }).catch(function () {
      App.settings = {};
    }).then(function () {
      if (App.route === 'settings') renderSettings();
      return checkSettingsPath();
    });
  }

  function checkSettingsPath() {
    var note = $('#path-note');
    var p = (App.settings && App.settings.destPath) || '';
    if (!note) return Promise.resolve();
    if (!p) {
      note.className = 'field-note is-muted';
      note.textContent = '还没有设置目标目录';
      return Promise.resolve();
    }
    note.className = 'field-note is-muted';
    note.textContent = '正在检查…';
    return api.fsCheck(p).then(function (r) {
      if (r.ok) {
        note.className = 'field-note is-ok';
        note.textContent = '可写 · 剩余 ' + fmtBytes(r.freeBytes) + (r.exists === false ? ' · 目录会在开始时创建' : '');
      } else {
        note.className = 'field-note is-danger';
        note.textContent = r.message || '这个目录不可用，请换一个位置';
      }
    }).catch(function (err) {
      note.className = 'field-note is-danger';
      note.textContent = (err && err.message) || '检查失败';
    });
  }

  function saveDest(path, announce) {
    var p = String(path || '').trim();
    if (!p) return Promise.resolve();
    if (!App.settings) App.settings = {};
    App.settings.destPath = p;
    var checked = checkSettingsPath();
    return checked.then(function () {
      return putSettings({ destPath: p }).then(function () {
        if (announce) toast('ok', '目标目录已保存', p);
        if (App.route === 'retrieve') checkDestSpace();
      }).catch(function () {});
    });
  }

  function syncClock(btn) {
    if (!btn) return;
    var old = btn.innerHTML;
    btn.disabled = true;
    btn.innerHTML = ico('loader', 'spin') + ' 同步中…';
    api.clockSync().then(function (r) {
      toast('ok', '校时完成', '偏差 ' + fmtOffset(r.offsetMs));
      return refreshStatus(true);
    }).catch(function () {}).then(function () {
      if (btn.isConnected) { btn.disabled = false; btn.innerHTML = old; }
      if (App.route === 'settings') {
        patchClockCard();
        checkSettingsPath();
      }
    });
  }

  function patchClockCard() {
    var st = App.status;
    if (!st || !st.clock) return;
    var kv = $('#clock-kv');
    if (kv) kv.innerHTML = clockKvHtml(st.clock);
    var srcBox = $('.sources');
    if (srcBox && Array.isArray(st.clock.sources)) {
      srcBox.innerHTML = st.clock.sources.length
        ? st.clock.sources.map(function (src) {
            return '<div class="src"><i class="dot ' + (src.ok ? 'dot-ok' : 'dot-danger') + '"></i>' +
              '<span class="src-host">' + esc(src.host) + '</span>' +
              '<span class="src-rtt">' + (src.ok ? fmtNum(src.rttMs) + ' ms' : '不可用') + '</span></div>';
          }).join('')
        : '<p class="panel-empty">还没有校时记录</p>';
    }
  }

  /* 常用位置全部来自后端 /api/fs/list 顶层字段，前端不猜路径、不重命名。
     飞牛上 downloads 通常是空的（用户目录里没有 Downloads/Desktop/Documents），
     这时只显示 roots，不给一排点不动的按钮。 */
  function normPathItem(x) {
    if (!x) return null;
    if (typeof x === 'string') return { name: '', path: x };
    if (!x.path) return null;
    return { name: x.name || '', path: x.path, kind: x.kind || '' };
  }

  /* 授权回调：用户在系统选择器里选完目录后，callback.html 会把结果 postMessage 回来，
     这里刷新一次授权目录列表。回调页没送达（部分移动端 opener 不可用）时，
     用户仍可用界面上的「刷新授权状态」按钮兜底。 */
  window.addEventListener('message', function (ev) {
    if (ev.origin !== window.location.origin) return;
    if (!ev.data || ev.data.type !== 'getout123:auth-result') return;
    App.fsMeta = null;
    loadFsMeta().then(function () {
      if (App.route === 'settings') renderSettings();
      if (App.route === 'retrieve') renderSelBar();
    });
  });

  function loadFsMeta() {
    if (App.fsMeta) return Promise.resolve(App.fsMeta);
    /* 同时拉两路：飞牛官方开放 API 给的「已授权目录」（用户真正能选的），
       以及我们自扫 /vol* 得到的兜底视图。桌面版前者 available:false，自动只剩后者。 */
    return Promise.all([
      api.fsList('').catch(function () { return null; }),
      api.fsAuthorized().catch(function () { return null; })
    ]).then(function (rs) {
      var r = rs[0] || {};
      var au = rs[1] || {};
      var meta = {
        downloads: (Array.isArray(r.downloads) ? r.downloads : []).map(normPathItem).filter(Boolean),
        homes: (Array.isArray(r.homeCandidates) ? r.homeCandidates : []).map(normPathItem).filter(Boolean),
        roots: (Array.isArray(r.roots) ? r.roots : []).map(normPathItem).filter(function (x) { return x && x.path; }),
        authorized: (Array.isArray(au.authorized) ? au.authorized : []).filter(function (x) { return x && x.path; }),
        available: au.available === true
      };
      /* 已授权目录永远排最前：它们是用户亲手授权的，能写。 */
      if (meta.authorized.length) {
        meta.roots = meta.authorized.map(function (a) {
          return { name: a.semanticPath || a.path, path: a.path, kind: 'granted' };
        }).concat(meta.roots);
      }
      App.fsMeta = meta;
      return meta;
    }).catch(function () {
      App.fsMeta = { downloads: [], homes: [], roots: [], authorized: [], available: false };
      return App.fsMeta;
    });
  }

  /* 选择落盘位置。
     飞牛上优先用**系统原生选择器**：它能列出「我的文件 / 外接存储 / 远程挂载」，
     而且用户选完系统会自动把该目录授权给本应用 —— 这才是"能选又能写"的正解。
     桌面版没有宿主，用我们自己的目录浏览器。 */
  function chooseDest() {
    var sdk = window.trimApp;
    if (sdk && typeof sdk.pickUserFile === 'function') {
      try {
        var p = sdk.pickUserFile({
          directory: true,
          title: '选择落盘位置',
          okText: '选择此目录',
          sidebarGroup: ['myFiles', 'external', 'remote', 'otherShare', 'favorites']
        });
        if (p && typeof p.then === 'function') {
          p.then(function (r) {
            if (!r || r.code !== 0 || !r.data || !r.data.length) return;
            var path = r.data[0];
            var input = $('#dest-input');
            if (input) input.value = path;
            saveDest(path, true);
            toast('ok', '已选择落盘位置', '该目录已授权给本应用');
          }).catch(function () {
            toast('warn', '系统选择器没打开', '已改用应用内目录浏览');
            openDirBrowser();
          });
          return;
        }
      } catch (e) { /* 落到下面 */ }
    }
    openDirBrowser();
  }

  function quickPathsHtml() {
    var m = App.fsMeta;
    if (!m) return '';
    var items = [];

    if (m.authorized && m.authorized.length) {
      /* 用户亲手授权给本应用的目录：这些是真正能落盘的位置，最该优先显示 */
      m.authorized.forEach(function (a) {
        items.push({
          name: (a.semanticPath || a.path) + (a.writable ? ' · 可写' : ' · 只读'),
          path: a.path
        });
      });
    } else if (m.downloads.length) {
      /* 下载/桌面这类真实存在的目录：用后端给的第一项 */
      items.push({ name: '下载', path: m.downloads[0].path });
      if (m.homes.length) items.push({ name: '主目录', path: m.homes[0].path });
    } else {
      /* 飞牛典型情况：只列 roots，已授权的排前面并标「可写」 */
      m.roots.slice().sort(function (a, b) {
        return (b.kind === 'granted' ? 1 : 0) - (a.kind === 'granted' ? 1 : 0);
      }).forEach(function (r) {
        items.push({ name: r.name + (r.kind === 'granted' ? ' · 可写' : ''), path: r.path });
      });
    }

    return items.map(function (p) {
      return '<button class="btn-quick" type="button" data-act="quick-path" data-path="' + esc(p.path) + '">' +
        esc(p.name) + '</button>';
    }).join('');
  }

  function quickPath(path) {
    if (!path) return;
    api.fsCheck(path).then(function (c) {
      if (c.exists === false) {
        toast('warn', '这个位置不存在', path);
        return;
      }
      if (!c.ok) {
        /* 飞牛上「我的文件」里的目录常因权限不可写，按后端 message 引导 */
        toast('warn', '这个位置不可写', c.message || '换一个「可写」的目录，或让管理员授权');
        return;
      }
      var input = $('#dest-input');
      if (input) input.value = path;
      saveDest(path, true);
    }).catch(function () {
      toast('warn', '无法检查这个位置', '请用「浏览…」手动选择');
    });
  }

  function doLogout() {
    confirmDialog('退出登录', '退出后正在跑的任务会暂停，需要重新扫码才能继续。', '退出登录', true).then(function (ok) {
      if (!ok) return;
      api.logout().then(function () {
        toast('ok', '已退出登录');
        App.rootTotal = null;
        App.sel.clear();
        App.selParent = '';
        return refreshStatus(true).then(function () {
          if (App.route === 'settings') return loadSettings();
          if (App.route === 'retrieve') return enterRetrieve();
          return null;
        });
      }).catch(function () {});
    });
  }

  function quitApp() {
    confirmDialog('退出应用', '退出会中断正在传输的下载，下次启动会从断点继续。', '退出应用', true).then(function (ok) {
      if (!ok) return;
      api.quit().then(function () {
        toast('ok', '应用已退出', '可以关闭这个页面了');
      }).catch(function () {});
    });
  }

  /* =========================================================
     10. 登录弹层
     ========================================================= */
  function loginHtml() {
    return '<div class="modal" role="dialog" aria-modal="true" aria-labelledby="login-title">' +
      '<div class="modal-head"><h2 id="login-title">登录 123 云盘</h2>' +
        '<button class="btn-icon" type="button" data-act="modal-close" aria-label="关闭">' + ico('x') + '</button></div>' +
      '<div class="qr-wrap">' +
        '<div class="qr-box"><img id="qr-img" alt="123 云盘登录二维码" src="data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7"></div>' +
        '<div class="qr-side">' +
          '<div class="qr-status" id="qr-status" aria-live="polite">正在生成二维码…</div>' +
          '<p class="qr-hint" id="qr-hint">用 123 云盘 App 扫一扫</p>' +
          '<p class="qr-note">扫码后请在手机上确认登录。</p>' +
          '<button class="btn btn-sm btn-ghost" type="button" data-act="qr-restart">' + ico('refresh') + ' 刷新二维码</button>' +
        '</div>' +
      '</div>' +
      '<details class="token-fallback">' +
        '<summary>粘贴 token 登录（兜底）</summary>' +
        '<div class="field">' +
          '<label class="lbl" for="token-input">token</label>' +
          '<textarea id="token-input" rows="3" spellcheck="false" autocomplete="off" placeholder="eyJ..."></textarea>' +
          '<button class="btn" type="button" data-act="token-login">用 token 登录</button>' +
        '</div>' +
      '</details>' +
    '</div>';
  }

  function openLogin() {
    openModal(loginHtml(), { onClose: stopQrPoll });
    startQr();
  }

  function setQrStatus(status, override) {
    var el = $('#qr-status');
    if (!el) return;
    var map = {
      0: '等待扫码',
      1: '已扫码，请在手机上确认',
      2: '你取消了登录，可重新扫码',
      3: '已登录',
      4: '二维码已过期，点二维码刷新'
    };
    el.textContent = override || map[status] || '等待扫码';
    el.className = 'qr-status' + (status === 3 ? ' is-ok' : (status === 2 || status === 4 ? ' is-danger' : ''));
    /* 过期时让二维码本身可点重开；其它状态取消可点，避免误触 */
    var box = $('.qr-box');
    if (box) {
      if (status === 4) {
        box.setAttribute('data-act', 'qr-restart');
        box.setAttribute('title', '点击刷新二维码');
      } else {
        box.removeAttribute('data-act');
        box.removeAttribute('title');
      }
    }
  }

  function startQr() {
    stopQrPoll();
    App.qrUniID = '';
    var img = $('#qr-img');
    if (img) img.style.visibility = 'hidden';
    setQrStatus(-1, '正在生成二维码…');
    setText('#qr-hint', '用 123 云盘 App 扫一扫');

    api.loginStart().then(function (r) {
      App.qrUniID = r.uniID || '';
      if (img && r.qrPng) {
        img.src = r.qrPng;
        img.style.visibility = 'visible';
      }
      setQrStatus(0);
      var mins = Math.round((Number(r.expireSec) || 300) / 60);
      setText('#qr-hint', '二维码 ' + mins + ' 分钟内有效 · 用 123 云盘 App 扫码');
      App.qrTimer = setInterval(pollQr, 2000);
    }).catch(function () {
      setQrStatus(-1, '二维码获取失败');
      setText('#qr-hint', '可以展开下方「粘贴 token 登录」兜底');
    });
  }

  function pollQr() {
    if (!App.qrUniID) return;
    api.loginPoll(App.qrUniID).then(function (r) {
      var status = typeof r.status === 'number' ? r.status : 0;
      setQrStatus(status);
      if (status === 3 || r.loggedIn === true) {
        stopQrPoll();
        if (App.modal) App.modal.close();
        onLoginSuccess();
        return;
      }
      if (status === 2) {
        /* 用户在手机上点了取消：这次扫码结束，但可以重开 */
        stopQrPoll();
        toast('warn', '你取消了登录', '可以点「刷新二维码」重新扫码');
        return;
      }
      /* status 4（二维码过期）不能停：
         后端生成二维码后会自己盯 10 分钟，用户晚确认也能落到 loggedIn=true。
         这里停掉轮询会让「已登录」永远到不了前端，所以继续每 2 秒问一次。 */
    }).catch(function () {
      stopQrPoll();
      setQrStatus(-1, '登录状态查询失败');
    });
  }

  function stopQrPoll() {
    if (App.qrTimer) { clearInterval(App.qrTimer); App.qrTimer = null; }
  }

  /* 登录成功后的全量刷新：按当前路由各自重拉，不用用户手点刷新 */
  function refreshAfterLogin() {
    App.rootTotal = null;      /* 登录后允许重新统计云盘文件数 */
    App.rootErr = '';
    App.paused.clear();
    return refreshStatus(false).then(function () {
      if (App.route === 'retrieve') {
        /* 登录态变了：清掉旧选择，回到根目录重拉列表 */
        App.sel.clear();
        App.selParent = '';
        App.est = null;
        stopScanPoll();
        return enterRetrieve();
      }
      if (App.route === 'tasks') return loadTasks(false);
      if (App.route === 'settings') return loadSettings();
      if (App.route === 'overview') {
        return api.files('0', 1, 1).then(function (d) {
          App.rootTotal = typeof d.total === 'number' ? d.total : (Array.isArray(d.items) ? d.items.length : null);
          App.rootErr = '';
          if (App.route === 'overview') patchOverview(App.status || {});
        }).catch(function (err) {
          App.rootTotal = -1;
          App.rootErr = (err && err.code) || '';
          if (App.route === 'overview') patchOverview(App.status || {});
        });
      }
      return null;
    });
  }

  function onLoginSuccess() {
    toast('ok', '登录成功，正在加载云盘数据');
    return refreshAfterLogin().then(function () {
      toast('ok', '云盘数据已就绪');
    }).catch(function () {
      toast('warn', '账号已登录，但数据加载失败', '可以手动点当前页的「刷新」重试');
    });
  }

  function tokenLogin(btn) {
    var el = $('#token-input');
    var v = el ? el.value.trim() : '';
    if (!v) {
      toast('warn', '请先粘贴 token', '在浏览器登录 123 云盘后可从请求头里取到');
      return;
    }
    if (btn) btn.disabled = true;
    api.loginToken(v).then(function (r) {
      if (App.modal) App.modal.close();
      onLoginSuccess();
      if (r && r.nickname) toast('ok', '账号 ' + r.nickname);
    }).catch(function () {
      if (btn) btn.disabled = false;
    });
  }

  /* =========================================================
     11. 内置目录浏览器
     ========================================================= */
  function dirBrowserHtml() {
    return '<div class="modal modal-dir" role="dialog" aria-modal="true" aria-labelledby="dir-title">' +
      '<div class="modal-head"><h2 id="dir-title">选择目标目录</h2>' +
        '<button class="btn-icon" type="button" data-act="modal-close" aria-label="关闭">' + ico('x') + '</button></div>' +
      '<div class="modal-body">' +
        '<div class="dirbar">' +
          '<button class="btn btn-xs" type="button" data-act="mb-roots">' + ico('hard-drive') + ' 此电脑</button>' +
          '<button class="btn btn-xs" type="button" data-act="mb-up" id="mb-up" disabled>' + ico('arrow-up') + ' 上一级</button>' +
          '<code class="dirpath" id="mb-path">此电脑</code>' +
        '</div>' +
        '<p class="hint-line">标「可写入」的目录才能直接落盘；「我的文件」里的目录通常需要管理员授权。</p>' +
        '<div class="dirlist" id="mb-list"></div>' +
      '</div>' +
      '<div class="modal-foot">' +
        '<div class="mkdir">' +
          '<input id="mb-new" type="text" spellcheck="false" autocomplete="off" placeholder="新文件夹名">' +
          '<button class="btn btn-xs" type="button" data-act="mb-mkdir">新建</button>' +
        '</div>' +
        '<div class="foot-actions">' +
          '<button class="btn" type="button" data-act="modal-close">取消</button>' +
          '<button class="btn btn-primary" type="button" data-act="mb-select">选择此目录</button>' +
        '</div>' +
      '</div>' +
    '</div>';
  }

  function openDirBrowser() {
    Browser.path = '';
    Browser.parent = '';
    Browser.roots = [];
    Browser.dirs = [];
    openModal(dirBrowserHtml(), {});
    loadDir('');
  }

  function loadDir(path) {
    var list = $('#mb-list');
    if (list) list.innerHTML = '<div class="empty-state">' + ico('loader', 'spin') + '<p>正在读取…</p></div>';
    /* 只有第一层需要拉授权目录：用户授权过的路径要排在最前并标「可写入」 */
    var authReq = (path || '') ? Promise.resolve(null) : api.fsAuthorized().catch(function () { return null; });
    return Promise.all([api.fsList(path || ''), authReq]).then(function (rs) {
      var r = rs[0] || {};
      var au = rs[1];
      Browser.path = r.path || '';
      Browser.parent = r.parent || '';
      Browser.roots = Array.isArray(r.roots) ? r.roots.slice() : [];
      Browser.dirs = Array.isArray(r.dirs) ? r.dirs : [];
      if (au && Array.isArray(au.authorized) && au.authorized.length) {
        var granted = au.authorized.map(function (a) {
          return {
            /* 名字只放语义化路径，「可写入」由下方的 chip 渲染，不要重复写两遍 */
            name: a.semanticPath || a.path,
            path: a.path,
            kind: 'granted'
          };
        });
        Browser.roots = granted.concat(Browser.roots);
      }
      renderDirBrowser('');
    }).catch(function (err) {
      renderDirBrowser((err && err.message) || '无法读取这个目录');
    });
  }

  function renderDirBrowser(err) {
    setText('#mb-path', Browser.path || '此电脑');
    var up = $('#mb-up');
    if (up) up.disabled = !Browser.path;
    var list = $('#mb-list');
    if (!list) return;

    var html = '';
    if (Browser.path) {
      html = Browser.dirs.map(function (d) {
        return '<button class="dirrow" type="button" data-act="mb-enter" data-path="' + esc(d.path) + '">' +
          ico('folder') + '<span>' + esc(d.name) + '</span>' + ico('chevron-right', 'ico-chev') + '</button>';
      }).join('');
    } else {
      /* 已授权给本应用的目录（kind=granted）是可写的，排前面并标出来；
         我的文件/应用文件夹通常是别的用户，选了往往写不进去。 */
      var roots = Browser.roots.slice().sort(function (a, b) {
        return (b.kind === 'granted' ? 1 : 0) - (a.kind === 'granted' ? 1 : 0);
      });
      html = roots.map(function (r) {
        var badge = r.kind === 'granted' ? '<span class="chip chip-ok">可写入</span>' : '';
        return '<button class="dirrow" type="button" data-act="mb-enter" data-path="' + esc(r.path) + '">' +
          ico('hard-drive') + '<span>' + esc(r.name) + '</span>' + badge + ico('chevron-right', 'ico-chev') + '</button>';
      }).join('');
    }

    if (err) {
      list.innerHTML = '<p class="panel-empty is-danger">' + esc(err) + '</p>';
      return;
    }
    if (!html) {
      list.innerHTML = '<p class="panel-empty">' + (Browser.path ? '这个目录下没有子目录' : '没有可显示的磁盘') + '</p>';
      return;
    }
    list.innerHTML = html;
  }

  function pickBrowserDir() {
    if (!Browser.path) {
      toast('warn', '还没有进入任何目录', '先进入一个磁盘或文件夹');
      return;
    }
    var path = Browser.path;
    if (App.modal) App.modal.close();
    var input = $('#dest-input');
    if (input) input.value = path;
    saveDest(path, true);
  }

  function makeDir() {
    var el = $('#mb-new');
    var name = el ? el.value.trim() : '';
    if (!Browser.path) {
      toast('warn', '请先进入一个磁盘', '根列表下不能新建文件夹');
      return;
    }
    if (!name) {
      toast('warn', '请先填写文件夹名');
      return;
    }
    var sep = /[\\/]$/.test(Browser.path) ? '' : '\\';
    var full = Browser.path + sep + name;
    api.mkdir(full).then(function () {
      toast('ok', '已创建文件夹', full);
      if (el) el.value = '';
      return loadDir(full);
    }).catch(function () {});
  }

  /* =========================================================
     12. 说明页
     ========================================================= */
  var ERROR_ROWS = [
    ['NO_LOGIN', '还没登录', '到「设置」里扫码登录，登录后队列会自动继续'],
    ['TRAFFIC_5113', '自用下载流量不足（不在闲时，或该文件不是本人首传）', '等到 02:00 重试；若免费时段内仍出现，说明该文件是转存/他人先传，只能扣自用流量'],
    ['NOT_ELIGIBLE', '这个文件不在免费范围（不是你自己首次上传的）', '换你自己首传的文件；或接受扣自用流量下载'],
    ['RISK_CONTROL', '触发了 123 的风控', '在浏览器里登录一次 123 云盘，或改密码后重试'],
    ['NOT_IN_WINDOW', '当前不在闲时窗口', '同上，等到 02:00 再跑'],
    ['DISK_FULL', '目标盘空间不够', '界面会显示缺多少，换个盘或清理空间'],
    ['BAD_PATH', '路径不可用', '在「设置」里用「浏览…」选一个可写目录'],
    ['SIGN_CHANGED', '123 的接口格式变了', '需要等应用更新，暂时无法取回']
  ];

  function enterHelp() {
    var steps = [
      ['登录', '设置 → 扫码登录 123 云盘。手机 App 扫一扫确认即可；扫码不方便时，弹层里还能粘贴 token 兜底。'],
      ['选文件', '取回 → 逐级进入云盘目录，勾选要取回的文件，确认目标目录和剩余空间是否够。'],
      ['等闲时', '02:00 进入免费时段后自动开始。也可以随时点「开始取回」先入队，队列会在闲时自动跑。']
    ];
    $('#view').innerHTML = '<div class="page">' +
      '<div class="page-head"><div><h1>说明</h1><p class="sub">三分钟搞清楚这个工具怎么用</p></div></div>' +

      '<section class="card">' +
        '<div class="card-head"><div><h2>这个工具是做什么的</h2><p class="card-sub">它为什么存在</p></div></div>' +
        '<p class="para">2026 年 12 月 9 日，123 云盘取消了免费用户每月赠送的下载流量。作为补偿，官方开放了每天 <b>02:00 – 09:00</b> 的「闲时免费取回本人私人文件」。</p>' +
        '<p class="para"><b>本工具只做一件事</b>：在你指定的时段，把你自己账号下的私人文件，自动取回到这台机器上。</p>' +
        '<p class="para">它要实现的目的：</p>' +
        '<ul class="purpose-list">' +
          '<li><b>不用守着</b> —— 睡前把文件排好队，凌晨两点它自己开工，九点前收工</li>' +
          '<li><b>不花钱</b> —— 闲时窗口内取回本人首传的文件，不限速、不限量、不扣自用下载流量</li>' +
          '<li><b>不丢进度</b> —— 断点续传，跨夜接着下，下了一半不会从头再来</li>' +
        '</ul>' +
        '<p class="para">它<b>不做</b>的事：</p>' +
        '<ul class="purpose-list">' +
          '<li>不是网盘客户端 —— 不提供上传、在线播放、分享或加速</li>' +
          '<li>不碰别人的文件 —— 只取回你自己账号下的文件</li>' +
          '<li>不提供流量 —— 流量由 123 云盘官方计费，本工具不代购、不参与、不从中获利</li>' +
        '</ul>' +
      '</section>' +

      '<section class="card">' +
        '<div class="card-head"><div><h2>三步上手</h2><p class="card-sub">第一次用按顺序走一遍</p></div></div>' +
        '<div class="steps">' +
          steps.map(function (s, i) {
            return '<div class="step"><div class="step-num">第 ' + (i + 1) + ' 步</div>' +
              '<div class="step-title">' + esc(s[0]) + '</div>' +
              '<p class="step-text">' + esc(s[1]) + '</p></div>';
          }).join('') +
        '</div>' +
      '</section>' +

      '<section class="card">' +
        '<div class="card-head"><div><h2>闲时窗口规则</h2><p class="card-sub">时间门槛 + 文件门槛，两个都满足才免费</p></div></div>' +
        '<p class="para"><b>时间门槛：</b>每天 <b>02:00 – 09:00</b>（不含 09:00 那一秒）。平台的免费时段可能调整，界面上的时间轴和这里用的是同一份配置。</p>' +
        '<p class="para"><b>文件门槛（更关键）：</b>必须是<b>你自己首次上传</b>的文件。判据是「全平台谁先传过这个文件」——别人先传过、你只是秒传保存下来的，下载照样扣自用流量。</p>' +
        '<ul class="rule-list">' +
          '<li><span class="rule-tag is-ok">免费</span>自己拍的照片、自己录的视频</li>' +
          '<li><span class="rule-tag is-ok">免费</span>自己写的文档、自己压的包</li>' +
          '<li><span class="rule-tag is-no">扣流量</span>从别人分享里<b>转存</b>的文件</li>' +
          '<li><span class="rule-tag is-no">扣流量</span>通过<b>秒传</b>保存的文件（别人先传过）</li>' +
          '<li><span class="rule-tag is-no">扣流量</span>从分享页直接下载的文件</li>' +
        '</ul>' +
        '<p class="para strong">转存的文件即使凌晨 2 点下载，照样扣自用流量。</p>' +
        '<p class="para">不满足文件门槛时，接口在免费时段内也会返回 <code>TRAFFIC_5113</code>，任务会被标成「不在免费范围」，不会一直重试卡在那里。</p>' +
        '<p class="para">窗口起止按<b>校时后的时钟</b>判断。机器时间不准会把开始时间算错，所以「设置 → 立即同步」建议每周点一次。</p>' +
      '</section>' +

      '<section class="card">' +
        '<div class="card-head"><div><h2>登录态可能偶尔失效</h2><p class="card-sub">万一失效，重扫一次即可</p></div></div>' +
        '<p class="para">123 的登录凭证通常能长期保持，本应用不会主动让它过期。</p>' +
        '<p class="para">万一某天提示「登录态失效」，重新扫一次码即可（约 10 秒）；任务和已下载的断点都不会丢，重扫后继续。</p>' +
        '<p class="para">如果提示「123 接口已变更」，那才可能是接口本身改了，等应用更新即可。</p>' +
      '</section>' +

      '<section class="card">' +
        '<div class="card-head"><div><h2>常见错误对照</h2><p class="card-sub">看到错误码先查这张表</p></div></div>' +
        '<div class="table-wrap"><table class="tbl"><thead><tr><th>错误码</th><th>什么意思</th><th>怎么办</th></tr></thead><tbody>' +
          ERROR_ROWS.map(function (r) {
            return '<tr><td>' + esc(r[0]) + '</td><td>' + esc(r[1]) + '</td><td>' + esc(r[2]) + '</td></tr>';
          }).join('') +
        '</tbody></table></div>' +
      '</section>' +

      '<div class="notice">' + ico('shield') +
        '<p>本工具仅用于取回本人上传的私人文件，不提供分享、分发能力。请只下载你有权保存的内容。</p></div>' +
    '</div>';
  }

  /* =========================================================
     13. 路由
     ========================================================= */
  var ROUTES = {
    overview: { label: '概览', enter: enterOverview },
    retrieve: { label: '取回', enter: enterRetrieve },
    tasks: { label: '任务', enter: enterTasks },
    settings: { label: '设置', enter: enterSettings },
    help: { label: '说明', enter: enterHelp }
  };

  function routeFromHash() {
    var m = /^#\/?([a-z]+)/.exec(location.hash || '');
    var r = m ? m[1] : 'overview';
    return ROUTES[r] ? r : 'overview';
  }

  function clearPageTimers() {
    if (App.pageTimer) { clearInterval(App.pageTimer); App.pageTimer = null; }
    if (App.scanTimer) { clearInterval(App.scanTimer); App.scanTimer = null; }
    if (App.estTimer) { clearTimeout(App.estTimer); App.estTimer = null; }
  }

  function handleRoute() {
    var route = routeFromHash();
    if (App.route === route && $('#view').childElementCount > 0) return Promise.resolve();
    clearPageTimers();
    App.route = route;

    $$('.nav-item').forEach(function (a) {
      var on = a.getAttribute('data-route') === route;
      a.classList.toggle('is-active', on);
      if (on) a.setAttribute('aria-current', 'page');
      else a.removeAttribute('aria-current');
    });
    document.title = ROUTES[route].label + ' · Get Out 123';

    var poll = route === 'overview' ? 1000 : (route === 'tasks' ? 5000 : 15000);
    setStatusPoll(poll);

    var done = ROUTES[route].enter();
    if (done && typeof done.then === 'function') {
      return done.catch(function (err) {
        if (App.route !== route) return;
        $('#view').innerHTML = '<div class="page"><div class="banner">' + ico('alert') +
          '<div><b>页面加载失败</b><p>' + esc((err && err.message) || '未知错误') + '</p></div></div></div>';
      }).then(function () {
        var view = $('#view');
        if (view) view.scrollTop = 0;
      });
    }
    var v = $('#view');
    if (v) v.scrollTop = 0;
    return Promise.resolve();
  }

  /* =========================================================
     14. 事件
     ========================================================= */
  var ACTIONS = {
    'modal-close': function () { if (App.modal) App.modal.close(); },
    'refresh-status': function () { refreshStatus(false).catch(function () {}); },

    'refresh-files': function () { loadFiles(false); },
    'dir-up': function () { dirUp(); },
    'crumb': function (el) { jumpCrumb(Number(el.getAttribute('data-index'))); },
    'enter-dir': function (el) { enterDir(el.getAttribute('data-id'), el.getAttribute('data-name')); },
    'toggle-item': function (el) { toggleItem(el.getAttribute('data-id')); },
    'select-page': function () { selectPage(); },
    'select-dirs': function () { selectAllDirs(); },
    'calc-size': function () { startEstimate(); },
    'precheck': function () { startPrecheck(); },
    'precheck-all': function () { startPrecheckAll(); },
    'select-free': function () { selectFree(); },
    'clear-sel': function () { clearSel(); },
    'load-more': function () { loadFiles(true); },
    'start-retrieve': function (el) { startRetrieve(el); },

    'tasks-refresh': function () { loadTasks(false); },
    'clear-done': function () { clearDone(); },
    'clear-all': function () { clearAll(); },
    'task-filter': function (el) {
      App.taskFilter = el.getAttribute('data-filter') || 'all';
      paintFilters();
      renderTaskList();
    },
    'task-pause': taskActionHandler('pause'),
    'task-resume': taskActionHandler('resume'),
    'task-retry': taskActionHandler('retry'),
    'task-skip': taskActionHandler('skip'),
    'task-paid-retry': function (el) { paidRetryClick(el); },

    'sync-clock': function (el) { syncClock(el); },
    'open-browser': function () { openDirBrowser(); },
    'auto-pick-open': function () { openAutoPick(); },
    'choose-dest': function () { chooseDest(); },
    'check-path': function () {
      var input = $('#dest-input');
      var p = input ? input.value.trim() : '';
      if (!p) {
        toast('warn', '请输入一个目录', '例如 D:\\123取回');
        return;
      }
      saveDest(p, true);
    },
    'quick-path': function (el) { quickPath(el.getAttribute('data-path')); },
    'open-login': function () { openLogin(); },
    'logout': function () { doLogout(); },
    'quit-app': function () { quitApp(); },

    'qr-restart': function () { startQr(); },
    'token-login': function (el) { tokenLogin(el); },

    'mb-roots': function () { loadDir(''); },
    'mb-up': function () { loadDir(Browser.parent || ''); },
    'mb-enter': function (el) { loadDir(el.getAttribute('data-path')); },
    'mb-select': function () { pickBrowserDir(); },
    'mb-mkdir': function () { makeDir(); }
  };

  function onDocClick(e) {
    var el = e.target.closest('[data-act]');
    if (!el) return;
    if (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA') return;
    var fn = ACTIONS[el.getAttribute('data-act')];
    if (!fn) return;
    if (el.tagName === 'A' || el.tagName === 'BUTTON') e.preventDefault();
    fn(el, e);
  }

  var CHANGE_HANDLERS = {
    'toggle-item': function (el) { toggleItem(el.getAttribute('data-id')); },
    'dest-input': function (el) {
      var p = el.value.trim();
      if (!p) {
        var note = $('#path-note');
        if (note) { note.className = 'field-note is-muted'; note.textContent = '还没有设置目标目录'; }
        return;
      }
      saveDest(p, false);
    },
    'toggle-setting': function (el) {
      var field = el.getAttribute('data-field');
      if (!field) return;
      var val = !!el.checked;
      if (App.settings) App.settings[field] = val;
      putSettings({}).then(function () {
        toast('ok', '已保存');
      }).catch(function () {
        el.checked = !val;
        if (App.settings) App.settings[field] = !val;
      });
    },
    'conc-input': function (el) {
      var n = Math.max(1, Math.min(4, Number(el.value) || 2));
      if (App.settings) App.settings.concurrency = n;
      putSettings({ concurrency: n }).catch(function () {});
    }
  };

  var INPUT_HANDLERS = {
    'conc-input': function (el) { setText('#conc-out', String(el.value)); }
  };

  function onDocChange(e) {
    var el = e.target.closest('[data-act]');
    if (!el) return;
    var fn = CHANGE_HANDLERS[el.getAttribute('data-act')];
    if (fn) fn(el, e);
  }
  function onDocInput(e) {
    var el = e.target.closest('[data-act]');
    if (!el) return;
    var fn = INPUT_HANDLERS[el.getAttribute('data-act')];
    if (fn) fn(el, e);
  }

  /* =========================================================
     15. 启动
     ========================================================= */
  function init() {
    document.addEventListener('click', onDocClick);
    document.addEventListener('change', onDocChange);
    document.addEventListener('input', onDocInput);
    window.addEventListener('hashchange', function () { handleRoute(); });

    setInterval(tickClock, 250);
    renderClockText();

    if (!location.hash) {
      try { history.replaceState(null, '', '#/overview'); } catch (e) { location.hash = '#/overview'; }
    }
    handleRoute();
    refreshStatus(true);
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();

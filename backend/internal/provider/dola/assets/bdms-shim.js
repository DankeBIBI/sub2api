/*
 * dola 安全 SDK(bdms)在 goja 里运行所需的浏览器环境垫片。
 *
 * 这里做三件事:
 *  1. 补浏览器全局对象(window/navigator/document/crypto/...),让 SDK 能完成环境探测;
 *  2. 模拟 webpack loadable 运行时,把 bdms-sdk.js 这个异步 chunk 的模块表挂上并允许 require;
 *  3. 把 fetch 换成"只记录不出网"的桩:SDK 包装 fetch 后会自动追加 a_bogus,
 *     桩里把签名后的 URL 记下来,再由 __sign 交给 Go 侧使用。
 *
 * 注意:goja 对部分内建不符合 ES 规范(原始类型不收 ToObject / TypedArray.from 不收字符串),
 * SDK 会因此抛 "Value is not an object",下面的兼容补丁是必需的。
 */
(function () {
  var g = globalThis;
  g.window = g;
  g.self = g;
  g.top = g;
  g.parent = g;
  g.frames = g;

  // ---- 定时器:不真正调度,直接同步执行一次即可 ----
  g.setTimeout = function (fn) {
    try {
      if (typeof fn === 'function') fn();
    } catch (e) {}
    return 1;
  };
  g.clearTimeout = function () {};
  g.setInterval = function () {
    return 1;
  };
  g.clearInterval = function () {};
  g.requestAnimationFrame = function (fn) {
    try {
      if (typeof fn === 'function') fn(Date.now());
    } catch (e) {}
    return 1;
  };
  g.cancelAnimationFrame = function () {};

  // ---- base64 ----
  var B64 = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';
  g.atob = function (s) {
    s = String(s).replace(/=+$/, '');
    var out = '',
      bits = 0,
      val = 0;
    for (var i = 0; i < s.length; i++) {
      var c = B64.indexOf(s.charAt(i));
      if (c < 0) continue;
      val = (val << 6) | c;
      bits += 6;
      if (bits >= 8) {
        bits -= 8;
        out += String.fromCharCode((val >> bits) & 0xff);
      }
    }
    return out;
  };
  g.btoa = function (s) {
    s = String(s);
    var out = '';
    for (var i = 0; i < s.length; i += 3) {
      var b0 = s.charCodeAt(i),
        b1 = s.charCodeAt(i + 1),
        b2 = s.charCodeAt(i + 2);
      out +=
        B64[b0 >> 2] +
        B64[((b0 & 3) << 4) | (b1 >> 4)] +
        (isNaN(b1) ? '=' : B64[((b1 & 15) << 2) | (b2 >> 6)]) +
        (isNaN(b2) ? '=' : B64[b2 & 63]);
    }
    return out;
  };

  // ---- 文本编解码 ----
  if (typeof g.TextEncoder === 'undefined') {
    g.TextEncoder = function () {};
    g.TextEncoder.prototype.encode = function (str) {
      str = String(str);
      var bytes = [];
      for (var i = 0; i < str.length; i++) {
        var c = str.charCodeAt(i);
        if (c < 0x80) bytes.push(c);
        else if (c < 0x800) bytes.push(0xc0 | (c >> 6), 0x80 | (c & 0x3f));
        else if (c >= 0xd800 && c <= 0xdbff) {
          var c2 = str.charCodeAt(++i);
          var cp = 0x10000 + ((c & 0x3ff) << 10) + (c2 & 0x3ff);
          bytes.push(0xf0 | (cp >> 18), 0x80 | ((cp >> 12) & 0x3f), 0x80 | ((cp >> 6) & 0x3f), 0x80 | (cp & 0x3f));
        } else bytes.push(0xe0 | (c >> 12), 0x80 | ((c >> 6) & 0x3f), 0x80 | (c & 0x3f));
      }
      return Uint8Array.from(bytes);
    };
  }
  if (typeof g.TextDecoder === 'undefined') {
    g.TextDecoder = function () {};
    g.TextDecoder.prototype.decode = function (buf) {
      buf = buf || new Uint8Array(0);
      var s = '';
      for (var i = 0; i < buf.length; i++) s += String.fromCharCode(buf[i]);
      return s;
    };
  }

  // ---- goja 兼容补丁 ----
  function toObj(v) {
    if (v === null || v === undefined) return v;
    if (typeof v === 'object' || typeof v === 'function') return v;
    return Object(v);
  }

  // TypedArray.from(<字符串>, mapper) 是常见写法,goja 不支持字符串源
  ['Int8Array', 'Uint8Array', 'Uint8ClampedArray', 'Int16Array', 'Uint16Array', 'Int32Array', 'Uint32Array', 'Float32Array', 'Float64Array'].forEach(
    function (name) {
      var C = g[name];
      if (!C || !C.from) return;
      var origFrom = C.from;
      C.from = function (src, mapFn, thisArg) {
        if (typeof src === 'string') {
          var chars = [];
          for (var i = 0; i < src.length; i++) chars.push(src.charAt(i));
          return origFrom.call(C, chars, mapFn, thisArg);
        }
        return origFrom.apply(C, arguments);
      };
    },
  );

  // Object / Reflect 的 ToObject 语义
  var _dp = Object.defineProperty;
  Object.defineProperty = function (v, k, d) {
    return _dp(toObj(v), k, d);
  };
  var _dps = Object.defineProperties;
  Object.defineProperties = function (v, d) {
    return _dps(toObj(v), d);
  };
  var _gopd = Object.getOwnPropertyDescriptor;
  Object.getOwnPropertyDescriptor = function (v, k) {
    return _gopd(toObj(v), k);
  };
  var _gopn = Object.getOwnPropertyNames;
  Object.getOwnPropertyNames = function (v) {
    return _gopn(toObj(v));
  };
  if (Object.getOwnPropertySymbols) {
    var _gops = Object.getOwnPropertySymbols;
    Object.getOwnPropertySymbols = function (v) {
      return _gops(toObj(v));
    };
  }
  if (typeof Reflect !== 'undefined') {
    var _rk = Reflect.ownKeys;
    Reflect.ownKeys = function (v) {
      return _rk(toObj(v));
    };
    ['getOwnPropertyDescriptor', 'defineProperty', 'get', 'set', 'has', 'deleteProperty', 'getPrototypeOf', 'setPrototypeOf', 'isExtensible', 'preventExtensions'].forEach(function (m) {
      var f = Reflect[m];
      if (!f) return;
      Reflect[m] = function (v) {
        var a = Array.prototype.slice.call(arguments);
        a[0] = toObj(v);
        return f.apply(Reflect, a);
      };
    });
  }

  // ---- crypto ----
  g.crypto = g.crypto || {};
  g.crypto.getRandomValues = function (arr) {
    for (var i = 0; i < arr.length; i++) arr[i] = Math.floor(Math.random() * 256);
    return arr;
  };
  g.crypto.randomUUID = function () {
    return 'xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx'.replace(/[xy]/g, function (c) {
      var r = (Math.random() * 16) | 0;
      return (c === 'x' ? r : (r & 3) | 8).toString(16);
    });
  };
  g.crypto.subtle = g.crypto.subtle || {
    digest: function () {
      return Promise.resolve(new ArrayBuffer(32));
    },
  };

  // ---- navigator / location / screen ----
  g.navigator = {
    userAgent: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/148.0.0.0 Safari/537.36',
    platform: 'Win32',
    language: 'zh-CN',
    languages: ['zh-CN', 'zh', 'en'],
    webdriver: false,
    cookieEnabled: true,
    hardwareConcurrency: 8,
    deviceMemory: 8,
    maxTouchPoints: 0,
    onLine: true,
    vendor: 'Google Inc.',
    plugins: { length: 0 },
    mimeTypes: { length: 0 },
    sendBeacon: function () {
      return true;
    },
  };
  g.location = {
    href: 'https://www.dola.com/chat/',
    protocol: 'https:',
    host: 'www.dola.com',
    hostname: 'www.dola.com',
    port: '',
    pathname: '/chat/',
    search: '',
    hash: '',
    origin: 'https://www.dola.com',
    assign: function () {},
    replace: function () {},
    reload: function () {},
  };
  g.screen = { width: 1920, height: 1080, availWidth: 1920, availHeight: 1040, colorDepth: 24, pixelDepth: 24 };
  g.innerWidth = 1280;
  g.innerHeight = 800;
  g.outerWidth = 1280;
  g.outerHeight = 800;
  g.devicePixelRatio = 1;
  g.scrollX = 0;
  g.scrollY = 0;

  // ---- storage ----
  function makeStorage() {
    var m = {};
    return {
      getItem: function (k) {
        return Object.prototype.hasOwnProperty.call(m, k) ? m[k] : null;
      },
      setItem: function (k, v) {
        m[k] = String(v);
      },
      removeItem: function (k) {
        delete m[k];
      },
      clear: function () {
        m = {};
      },
      key: function (i) {
        return Object.keys(m)[i] || null;
      },
      get length() {
        return Object.keys(m).length;
      },
    };
  }
  g.localStorage = makeStorage();
  g.sessionStorage = makeStorage();

  // ---- document(极简 DOM) ----
  function makeEl(tag) {
    var el = {
      tagName: String(tag || 'div').toUpperCase(),
      nodeName: String(tag || 'div').toUpperCase(),
      style: {},
      childNodes: [],
      children: [],
      attributes: {},
      dataset: {},
      classList: {
        add: function () {},
        remove: function () {},
        contains: function () {
          return false;
        },
      },
      innerHTML: '',
      outerHTML: '',
      textContent: '',
      innerText: '',
      value: '',
      checked: false,
      width: 0,
      height: 0,
      setAttribute: function (k, v) {
        el.attributes[k] = v;
      },
      getAttribute: function (k) {
        return Object.prototype.hasOwnProperty.call(el.attributes, k) ? el.attributes[k] : null;
      },
      removeAttribute: function (k) {
        delete el.attributes[k];
      },
      hasAttribute: function (k) {
        return k in el.attributes;
      },
      appendChild: function (c) {
        el.childNodes.push(c);
        return c;
      },
      removeChild: function (c) {
        return c;
      },
      insertBefore: function (c) {
        el.childNodes.unshift(c);
        return c;
      },
      replaceChild: function (c) {
        return c;
      },
      addEventListener: function () {},
      removeEventListener: function () {},
      dispatchEvent: function () {
        return true;
      },
      getElementsByTagName: function () {
        return [];
      },
      querySelector: function () {
        return null;
      },
      querySelectorAll: function () {
        return [];
      },
      getBoundingClientRect: function () {
        return { top: 0, left: 0, right: 0, bottom: 0, width: 0, height: 0, x: 0, y: 0 };
      },
      cloneNode: function () {
        return makeEl(tag);
      },
      contains: function () {
        return false;
      },
      focus: function () {},
      blur: function () {},
      click: function () {},
      toDataURL: function () {
        return 'data:,';
      },
      getContext: function () {
        return null;
      },
    };
    return el;
  }
  var docEl = makeEl('html');
  var head = makeEl('head');
  var body = makeEl('body');
  g.document = {
    documentElement: docEl,
    head: head,
    body: body,
    cookie: '',
    readyState: 'complete',
    visibilityState: 'visible',
    hidden: false,
    title: 'Dola',
    characterSet: 'UTF-8',
    charset: 'UTF-8',
    referrer: '',
    domain: 'www.dola.com',
    URL: 'https://www.dola.com/chat/',
    createElement: function (t) {
      return makeEl(t);
    },
    createElementNS: function (ns, t) {
      return makeEl(t);
    },
    createTextNode: function (t) {
      var n = makeEl('text');
      n.textContent = t;
      return n;
    },
    createDocumentFragment: function () {
      return makeEl('fragment');
    },
    getElementById: function () {
      return null;
    },
    getElementsByTagName: function () {
      return [head, body];
    },
    getElementsByClassName: function () {
      return [];
    },
    querySelector: function () {
      return null;
    },
    querySelectorAll: function () {
      return [];
    },
    addEventListener: function () {},
    removeEventListener: function () {},
    dispatchEvent: function () {
      return true;
    },
    write: function () {},
    writeln: function () {},
    open: function () {},
    close: function () {},
    hasFocus: function () {
      return true;
    },
    execCommand: function () {
      return true;
    },
    currentScript: null,
    scripts: [],
    styleSheets: [],
    images: [],
    forms: [],
    links: [],
  };

  // ---- history / performance ----
  g.history = {
    length: 1,
    state: null,
    pushState: function () {},
    replaceState: function () {},
    back: function () {},
    forward: function () {},
    go: function () {},
  };
  g.performance = {
    now: function () {
      return Date.now() - (g.__t0 || (g.__t0 = Date.now()));
    },
    timing: {},
    navigation: { type: 0 },
    timeOrigin: Date.now(),
    getEntriesByType: function () {
      return [];
    },
    mark: function () {},
    measure: function () {},
  };

  // ---- 事件与观察者 ----
  g.Event = function (t) {
    this.type = t;
  };
  g.CustomEvent = g.Event;
  g.MutationObserver = function () {
    this.observe = function () {};
    this.disconnect = function () {};
    this.takeRecords = function () {
      return [];
    };
  };
  g.IntersectionObserver = g.MutationObserver;
  g.PerformanceObserver = g.MutationObserver;
  g.ResizeObserver = g.MutationObserver;

  // ---- 网络桩:只记录,不出网 ----
  g.__hits = [];
  g.fetch = function (input, init) {
    try {
      var url = typeof input === 'string' ? input : (input && input.url) || String(input);
      g.__hits.push({
        url: String(url),
        method: (init && init.method) || 'GET',
        body: init && typeof init.body === 'string' ? init.body : null,
      });
    } catch (e) {}
    return Promise.resolve({
      ok: true,
      status: 200,
      statusText: 'OK',
      url: String(input),
      headers: { get: function () { return null; } },
      text: function () {
        return Promise.resolve('');
      },
      json: function () {
        return Promise.resolve({});
      },
    });
  };
  g.Request = function (url, init) {
    this.url = String(url);
    this.method = (init && init.method) || 'GET';
  };
  g.Headers = function () {
    this.get = function () {
      return null;
    };
    this.set = function () {};
    this.append = function () {};
  };
  g.Response = function () {
    this.ok = true;
    this.status = 200;
    this.text = function () {
      return Promise.resolve('');
    };
  };
  g.XMLHttpRequest = function () {
    this.readyState = 0;
    this.status = 0;
    this.open = function (m, u) {
      this.__m = m;
      this.__u = u;
    };
    this.setRequestHeader = function () {};
    this.send = function (b) {
      this.__b = b;
    };
    this.abort = function () {};
    this.addEventListener = function () {};
    this.removeEventListener = function () {};
    this.getResponseHeader = function () {
      return null;
    };
    this.getAllResponseHeaders = function () {
      return '';
    };
  };
  g.WebSocket = function (url) {
    this.url = url;
    this.readyState = 0;
    this.send = function () {};
    this.close = function () {};
    this.addEventListener = function () {};
    this.removeEventListener = function () {};
  };
  g.EventSource = function (url) {
    this.url = url;
    this.close = function () {};
    this.addEventListener = function () {};
  };

  // ---- 迷你 webpack 运行时:接管 loadable chunk 的注册 ----
  g.__chunkModules = {};
  g.__chunkCache = {};
  g.self.__LOADABLE_LOADED_CHUNKS__ = {
    push: function (arg) {
      var mods = arg && arg[1];
      if (mods) {
        for (var k in mods) {
          if (Object.prototype.hasOwnProperty.call(mods, k)) g.__chunkModules[k] = mods[k];
        }
      }
      return 1;
    },
    length: 0,
  };
  g.__webpack_require__ = function (id) {
    var cached = g.__chunkCache[id];
    if (cached) return cached.exports;
    var fn = g.__chunkModules[id];
    if (!fn) throw new Error('webpack module not found: ' + id);
    var module = { id: id, exports: {}, loaded: false };
    g.__chunkCache[id] = module;
    fn(module, module.exports, g.__webpack_require__);
    module.loaded = true;
    return module.exports;
  };
  var wr = g.__webpack_require__;
  wr.d = function (exports, def) {
    for (var k in def) {
      if (Object.prototype.hasOwnProperty.call(def, k)) Object.defineProperty(exports, k, { get: def[k], enumerable: true });
    }
  };
  wr.r = function (exports) {
    if (typeof Symbol !== 'undefined' && Symbol.toStringTag) Object.defineProperty(exports, Symbol.toStringTag, { value: 'Module' });
    Object.defineProperty(exports, '__esModule', { value: true });
  };
  wr.n = function (m) {
    var getter = m && m.__esModule
      ? function () {
          return m['default'];
        }
      : function () {
          return m;
        };
    getter.a = getter;
    return getter;
  };
  wr.o = function (o, p) {
    return Object.prototype.hasOwnProperty.call(o, p);
  };
  wr.p = 'https://sf-flow-web-cdn.ciciai.com/obj/ocean-flow-web-sg/dola_web/static/js/';
  wr.g = g;
  wr.m = g.__chunkModules;
  wr.c = g.__chunkCache;
  wr.e = function () {
    return Promise.resolve();
  };
  wr.u = function (i) {
    return 'static/js/async/' + i + '.js';
  };
  wr.l = function (url, done) {
    if (done) done({ type: 'error' });
  };
  wr.f = {};
  wr.f.j = function () {
    return Promise.resolve();
  };
  g.__webpack_public_path__ = wr.p;

  // ---- 对外签名入口:调用被 SDK 包装过的 fetch,拿回带 a_bogus 的 URL ----
  g.__sign = function (url, body, method) {
    g.__hits.length = 0;
    try {
      var p = g.fetch(url, { method: method || 'POST', body: body || '' });
      if (p && p.then) p.then(function () {}, function () {});
    } catch (e) {
      return 'THROW ' + e;
    }
    return g.__hits.length ? g.__hits[0].url : 'NOHIT';
  };
})();

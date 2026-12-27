package web

import (
	"fmt"
	"html/template"
	"net/http"
)

type subStatusPageData struct {
	ClientEmail  string
	SubID        string
	SubURL       string
	StatusLabel  string
	StatusTone   string
	UsedText     string
	TotalText    string
	RemainText   string
	ExpireText   string
	UploadText   string
	DownloadText string
	ProgressPct  int
	RawPayload   string
	CSPNonce     string
}

func formatBytesEN(b int64) string {
	if b < 0 {
		b = 0
	}
	const (
		kb = 1024.0
		mb = kb * 1024.0
		gb = mb * 1024.0
		tb = gb * 1024.0
	)
	v := float64(b)
	switch {
	case v >= tb:
		return fmt.Sprintf("%.2f TB", v/tb)
	case v >= gb:
		return fmt.Sprintf("%.2f GB", v/gb)
	case v >= mb:
		return fmt.Sprintf("%.2f MB", v/mb)
	case v >= kb:
		return fmt.Sprintf("%.2f KB", v/kb)
	default:
		return fmt.Sprintf("%d B", b)
	}
}

var subStatusTemplate = template.Must(template.New("subStatus").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1.0" />
  <title>Subscription Status - {{.ClientEmail}}</title>
  <style>
    :root {
      color-scheme: dark;
      --bg: #0b0f14;
      --card: #121821;
      --card-2: #17202c;
      --border: #253244;
      --text: #e6edf3;
      --muted: #8b9bb0;
      --accent: #22c55e;
      --accent-soft: rgba(34, 197, 94, 0.14);
      --warn: #f59e0b;
      --danger: #ef4444;
    }
    * { box-sizing: border-box; }
    body {
      margin: 0;
      padding: 24px 16px;
      font-family: ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
      background: var(--bg);
      color: var(--text);
      line-height: 1.5;
    }
    .wrap {
      max-width: 880px;
      margin: 0 auto;
    }
    .card {
      background: var(--card);
      border: 1px solid var(--border);
      border-radius: 14px;
      padding: 20px;
      margin-bottom: 16px;
    }
    .header {
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      justify-content: space-between;
      gap: 12px;
    }
    .title {
      margin: 0;
      font-size: 1.2rem;
      font-weight: 700;
      word-break: break-all;
    }
    .badge {
      display: inline-flex;
      align-items: center;
      padding: 4px 10px;
      border-radius: 999px;
      font-size: 0.8rem;
      font-weight: 600;
      background: var(--accent-soft);
      color: var(--accent);
      border: 1px solid rgba(34, 197, 94, 0.35);
    }
    .badge.warn {
      color: var(--warn);
      background: rgba(245, 158, 11, 0.14);
      border-color: rgba(245, 158, 11, 0.35);
    }
    .badge.danger {
      color: var(--danger);
      background: rgba(239, 68, 68, 0.14);
      border-color: rgba(239, 68, 68, 0.35);
    }
    .grid {
      display: grid;
      grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
      gap: 12px;
      margin-top: 16px;
    }
    .stat {
      background: var(--card-2);
      border: 1px solid var(--border);
      border-radius: 10px;
      padding: 12px;
    }
    .stat-label {
      font-size: 0.78rem;
      color: var(--muted);
      margin-bottom: 4px;
    }
    .stat-val {
      font-size: 1rem;
      font-weight: 700;
      word-break: break-word;
    }
    .bar-wrap {
      margin-top: 14px;
      height: 8px;
      border-radius: 999px;
      background: var(--card-2);
      overflow: hidden;
      border: 1px solid var(--border);
    }
    .bar-fill {
      height: 100%;
      width: {{.ProgressPct}}%;
      background: var(--accent);
      transition: width 0.25s ease;
    }
    .url-box {
      display: flex;
      flex-wrap: wrap;
      gap: 8px;
      margin-top: 14px;
    }
    .url-input {
      flex: 1 1 320px;
      background: var(--card-2);
      color: var(--text);
      border: 1px solid var(--border);
      border-radius: 8px;
      padding: 9px 12px;
      font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
      font-size: 0.85rem;
    }
    button {
      background: var(--card-2);
      color: var(--text);
      border: 1px solid var(--border);
      border-radius: 8px;
      padding: 9px 14px;
      font-size: 0.85rem;
      font-weight: 600;
      cursor: pointer;
    }
    button:hover {
      border-color: var(--accent);
    }
    button.primary {
      background: var(--accent);
      color: #07110a;
      border-color: var(--accent);
    }
    .section-head {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 10px;
      margin-bottom: 12px;
    }
    .section-title {
      margin: 0;
      font-size: 1rem;
      font-weight: 700;
    }
    .cfg-list {
      display: flex;
      flex-direction: column;
      gap: 10px;
    }
    .cfg-item {
      background: var(--card-2);
      border: 1px solid var(--border);
      border-radius: 10px;
      padding: 12px;
      display: flex;
      flex-direction: column;
      gap: 8px;
    }
    .cfg-top {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
    }
    .cfg-name {
      font-weight: 700;
      font-size: 0.92rem;
      word-break: break-all;
    }
    .cfg-actions {
      display: flex;
      gap: 8px;
      flex-shrink: 0;
    }
    .cfg-uri {
      font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
      font-size: 0.78rem;
      color: var(--muted);
      word-break: break-all;
      max-height: 64px;
      overflow-y: auto;
    }
    pre.raw-box {
      margin: 0;
      padding: 12px;
      background: var(--card-2);
      border: 1px solid var(--border);
      border-radius: 10px;
      font-size: 0.78rem;
      white-space: pre-wrap;
      word-break: break-all;
      max-height: 240px;
      overflow: auto;
    }
    .modal-backdrop {
      position: fixed;
      inset: 0;
      background: rgba(0, 0, 0, 0.72);
      display: none;
      align-items: center;
      justify-content: center;
      padding: 16px;
      z-index: 50;
    }
    .modal-backdrop.open {
      display: flex;
    }
    .modal-card {
      background: var(--card);
      border: 1px solid var(--border);
      border-radius: 14px;
      padding: 20px;
      max-width: 360px;
      width: 100%;
      text-align: center;
    }
    .qr-canvas {
      display: block;
      margin: 12px auto;
      background: #ffffff;
      padding: 8px;
      border-radius: 8px;
    }
    .toast {
      position: fixed;
      bottom: 20px;
      right: 20px;
      background: var(--accent);
      color: #07110a;
      font-weight: 700;
      font-size: 0.85rem;
      padding: 10px 14px;
      border-radius: 8px;
      opacity: 0;
      pointer-events: none;
      transform: translateY(8px);
      transition: all 0.2s ease;
      z-index: 60;
    }
    .toast.show {
      opacity: 1;
      transform: translateY(0);
    }
  </style>
</head>
<body>
  <div class="wrap">
    <div class="card">
      <div class="header">
        <h1 class="title">{{.ClientEmail}}</h1>
        <span class="badge {{.StatusTone}}">{{.StatusLabel}}</span>
      </div>

      <div class="bar-wrap" aria-hidden="true">
        <div class="bar-fill"></div>
      </div>

      <div class="grid">
        <div class="stat">
          <div class="stat-label">Used / Total</div>
          <div class="stat-val">{{.UsedText}} / {{.TotalText}}</div>
        </div>
        <div class="stat">
          <div class="stat-label">Remaining</div>
          <div class="stat-val">{{.RemainText}}</div>
        </div>
        <div class="stat">
          <div class="stat-label">Expires</div>
          <div class="stat-val">{{.ExpireText}}</div>
        </div>
        <div class="stat">
          <div class="stat-label">Upload / Download</div>
          <div class="stat-val">{{.UploadText}} / {{.DownloadText}}</div>
        </div>
      </div>

      <div class="url-box">
        <input id="subUrlInput" class="url-input" type="text" readonly value="{{.SubURL}}" />
        <button id="copySubBtn" class="primary" type="button">Copy Subscription</button>
        <button id="downloadConfBtn" class="primary" type="button" style="display:none;">Download .conf</button>
        <button id="copyAllBtn" type="button">Copy All Configs</button>
        <button id="subQrBtn" type="button">Config QR</button>
        <button id="toggleRawBtn" type="button">Raw Output</button>
      </div>
    </div>

    <div class="card">
      <div class="section-head">
        <h2 class="section-title">Decoded Configs <span id="cfgCount">0</span></h2>
      </div>
      <div id="cfgList" class="cfg-list"></div>
    </div>

    <div id="rawSection" class="card" style="display:none;">
      <div class="section-head">
        <h2 class="section-title">Raw Subscription Payload</h2>
      </div>
      <pre id="rawOutput" class="raw-box"></pre>
    </div>
  </div>

  <div id="qrModal" class="modal-backdrop" role="dialog" aria-modal="true" aria-labelledby="qrTitle">
    <div class="modal-card">
      <h3 id="qrTitle" style="margin:0 0 6px 0;">QR Code</h3>
      <div id="qrSubtitle" style="font-size:0.82rem;color:var(--muted);word-break:break-all;"></div>
      <canvas id="qrImg" class="qr-canvas" width="248" height="248"></canvas>
      <button id="closeQrBtn" type="button">Close</button>
    </div>
  </div>

  <div id="toast" class="toast">Copied</div>

  <script id="rawSubPayload" type="application/json">{{.RawPayload}}</script>
  <script nonce="{{.CSPNonce}}">
    (function () {
      var ALLOWED_SCHEMES = [
        "vmess", "vless", "trojan", "ss", "ssr",
        "hysteria", "hysteria2", "hy2", "tuic",
        "wireguard", "wg", "vpn", "socks", "socks5",
        "anytls", "juicity", "naive+https", "tg"
      ];

      function showToast(msg) {
        var el = document.getElementById("toast");
        if (!el) return;
        el.textContent = msg || "Copied";
        el.classList.add("show");
        clearTimeout(window.__fapToastTimer);
        window.__fapToastTimer = setTimeout(function () {
          el.classList.remove("show");
        }, 1800);
      }

      function copyText(text, label) {
        if (!text) return;
        if (navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(text).then(function () {
            showToast(label || "Copied");
          }).catch(function () {
            fallbackCopy(text, label);
          });
        } else {
          fallbackCopy(text, label);
        }
      }

      function fallbackCopy(text, label) {
        var ta = document.createElement("textarea");
        ta.value = text;
        ta.style.position = "fixed";
        ta.style.opacity = "0";
        document.body.appendChild(ta);
        ta.focus();
        ta.select();
        try {
          document.execCommand("copy");
          showToast(label || "Copied");
        } catch (_) {}
        document.body.removeChild(ta);
      }

      function readRawPayload() {
        var scriptEl = document.getElementById("rawSubPayload");
        if (!scriptEl) return "";
        var rawText = scriptEl.textContent || "";
        try {
          var parsed = JSON.parse(rawText);
          if (typeof parsed === "string") return parsed;
        } catch (_) {}
        return rawText;
      }

      function tryDecodeBase64Body(input) {
        var cleaned = String(input || "").replace(/[\s\r\n\t]+/g, "");
        if (!cleaned || cleaned.length < 4) return null;
        if (!/^[A-Za-z0-9+/_=-]+$/.test(cleaned)) return null;

        var std = cleaned.replace(/-/g, "+").replace(/_/g, "/");
        var rem = std.length % 4;
        if (rem === 1) return null;
        if (rem > 0) {
          std += "=".repeat(4 - rem);
        }

        try {
          var bin = atob(std);
          var bytes = new Uint8Array(bin.length);
          for (var i = 0; i < bin.length; i++) {
            bytes[i] = bin.charCodeAt(i);
          }
          var decoded = new TextDecoder("utf-8", { fatal: false }).decode(bytes);
          if (!decoded || decoded.indexOf("\uFFFD") !== -1) {
            return null;
          }
          return decoded;
        } catch (_) {
          return null;
        }
      }

      function hasAllowedScheme(line) {
        var idx = line.indexOf("://");
        if (idx <= 0) return false;
        var scheme = line.slice(0, idx).toLowerCase();
        return ALLOWED_SCHEMES.indexOf(scheme) !== -1;
      }

      function isWireGuardConf(txt) {
        var s = String(txt || "").trim();
        return s.indexOf("[Interface]") === 0 && s.indexOf("[Peer]") !== -1;
      }

      function downloadWireGuardConf(confText, label) {
        var txt = String(confText || "").trim();
        if (!txt) return;
        var titleEl = document.querySelector("h1");
        var base = String(label || (titleEl ? titleEl.textContent : "") || "wireguard").trim();
        var safe = base.replace(/[^a-zA-Z0-9_-]+/g, "_").replace(/^_+|_+$/g, "").slice(0, 15).replace(/[_-]+$/g, "") || "wg0";
        var blob = new Blob([txt + "\n"], { type: "text/plain;charset=utf-8" });
        var a = document.createElement("a");
        a.href = URL.createObjectURL(blob);
        a.download = "wg_" + Math.random().toString(36).slice(2, 10) + ".conf";
        document.body.appendChild(a);
        a.click();
        setTimeout(function () { URL.revokeObjectURL(a.href); a.remove(); }, 500);
        showToast("Downloaded " + safe + ".conf");
      }

      function decodeSubscriptionBody(rawBody) {
        var text = String(rawBody || "").trim();
        if (!text) return [];

        if (isWireGuardConf(text)) {
          return [text];
        }

        var decoded = tryDecodeBase64Body(text);
        if (decoded !== null && decoded.trim() !== "") {
          text = decoded.trim();
        }

        if (isWireGuardConf(text)) {
          return [text];
        }

        var parts = text.split(/[\r\n]+/);
        var links = [];
        for (var i = 0; i < parts.length; i++) {
          var ln = parts[i].trim();
          if (!ln || ln.charAt(0) === "#") continue;
          if (hasAllowedScheme(ln)) {
            links.push(ln);
          }
        }
        return links;
      }

      function extractConfigLabel(uri, index) {
        if (isWireGuardConf(uri)) {
          var titleEl = document.querySelector("h1");
          var baseName = titleEl ? String(titleEl.textContent || "").trim() : "";
          return (baseName ? baseName + " — " : "") + "WireGuard (.conf)";
        }
        var hashIdx = uri.indexOf("#");
        if (hashIdx !== -1 && hashIdx < uri.length - 1) {
          var frag = uri.slice(hashIdx + 1);
          try {
            var name = decodeURIComponent(frag).trim();
            if (name) return name;
          } catch (_) {
            if (frag.trim()) return frag.trim();
          }
        }
        var schemeEnd = uri.indexOf("://");
        var prefix = schemeEnd > 0 ? uri.slice(0, schemeEnd).toUpperCase() : "NODE";
        return prefix + " #" + (index + 1);
      }

      function makeSubQRCanvas(text, sizePx) {
        var px = sizePx || 248;
        var raw = String(text || "");
        var utf8 = unescape(encodeURIComponent(raw));
        var bytes = [];
        for (var i = 0; i < utf8.length; i++) bytes.push(utf8.charCodeAt(i));

        var VERSIONS = [
          0, 17, 32, 53, 78, 106, 134, 154, 192, 230, 271,
          321, 367, 425, 458, 520, 586, 644, 718, 792, 858,
          929, 1003, 1091, 1171, 1273, 1367, 1465, 1528, 1628, 1732,
          1840, 1952, 2068, 2188, 2303, 2431, 2563, 2699, 2809, 2953
        ];
        var ver = 1;
        while (ver <= 40 && VERSIONS[ver] < bytes.length + 2) ver++;
        if (ver > 40) ver = 40;

        var EC_BLOCKS = [
          null,
          [1,19,7],[1,34,10],[1,55,15],[1,80,20],[1,108,26],
          [2,68,18],[2,78,20],[2,97,24],[2,116,30],[4,68,18],
          [4,81,20],[4,92,24],[4,107,26],[4,115,30],[6,87,22],
          [6,98,24],[6,107,28],[6,120,30],[8,113,28],[8,107,28],
          [8,116,28],[9,115,30],[9,121,30],[10,117,30],[12,106,26],
          [12,114,28],[12,122,30],[13,117,30],[14,116,30],[15,115,30],
          [16,115,30],[17,115,30],[18,115,30],[19,115,30],[19,121,30],
          [20,117,30],[21,116,30],[22,115,30],[24,117,30],[25,115,30]
        ];
        var info = EC_BLOCKS[ver];
        var numBlocks = info[0], dataPerBlock = info[1], ecPerBlock = info[2];
        var totalData = numBlocks * dataPerBlock;

        var bits = [];
        function pushBits(val, len) {
          for (var b = len - 1; b >= 0; b--) bits.push((val >>> b) & 1);
        }
        pushBits(4, 4);
        pushBits(bytes.length, ver < 10 ? 8 : 16);
        for (var j = 0; j < bytes.length && bits.length + 8 <= totalData * 8; j++) {
          pushBits(bytes[j], 8);
        }
        var rem = totalData * 8 - bits.length;
        if (rem > 0) pushBits(0, Math.min(4, rem));
        while (bits.length % 8 !== 0) bits.push(0);
        var codewords = [];
        for (var k = 0; k < bits.length; k += 8) {
          var v = 0;
          for (var m = 0; m < 8; m++) v = (v << 1) | bits[k + m];
          codewords.push(v);
        }
        var pads = [0xec, 0x11], pi = 0;
        while (codewords.length < totalData) { codewords.push(pads[pi]); pi ^= 1; }

        var GF_EXP = new Array(512), GF_LOG = new Array(256), x = 1;
        for (var e = 0; e < 255; e++) {
          GF_EXP[e] = x; GF_LOG[x] = e;
          x <<= 1; if (x & 256) x ^= 0x11d;
        }
        for (var e2 = 255; e2 < 512; e2++) GF_EXP[e2] = GF_EXP[e2 - 255];
        function gfMul(a, b) { return (a === 0 || b === 0) ? 0 : GF_EXP[GF_LOG[a] + GF_LOG[b]]; }
        var gen = [1];
        for (var d = 0; d < ecPerBlock; d++) {
          var next = new Array(gen.length + 1).fill(0);
          var root = GF_EXP[d];
          for (var g = 0; g < gen.length; g++) {
            next[g] ^= gen[g];
            next[g + 1] ^= gfMul(gen[g], root);
          }
          gen = next;
        }
        function rsEncode(data) {
          var msg = data.concat(new Array(ecPerBlock).fill(0));
          for (var p = 0; p < data.length; p++) {
            var coef = msg[p];
            if (coef !== 0) {
              for (var q = 0; q < gen.length; q++) msg[p + q] ^= gfMul(gen[q], coef);
            }
          }
          return msg.slice(data.length);
        }

        var blocks = [], ecBlocks = [];
        for (var bl = 0; bl < numBlocks; bl++) {
          var slice = codewords.slice(bl * dataPerBlock, (bl + 1) * dataPerBlock);
          blocks.push(slice);
          ecBlocks.push(rsEncode(slice));
        }
        var stream = [];
        for (var c1 = 0; c1 < dataPerBlock; c1++) {
          for (var b1 = 0; b1 < numBlocks; b1++) stream.push(blocks[b1][c1]);
        }
        for (var c2 = 0; c2 < ecPerBlock; c2++) {
          for (var b2 = 0; b2 < numBlocks; b2++) stream.push(ecBlocks[b2][c2]);
        }

        var size = ver * 4 + 17;
        var mod = Array.from({ length: size }, function() { return new Array(size).fill(null); });
        var isFunc = Array.from({ length: size }, function() { return new Array(size).fill(false); });
        function setFunc(r, c, val) {
          if (r >= 0 && r < size && c >= 0 && c < size) { mod[r][c] = val; isFunc[r][c] = true; }
        }
        function drawFinder(r, c) {
          for (var dr = -1; dr <= 7; dr++) {
            for (var dc = -1; dc <= 7; dc++) {
              var on = dr >= 0 && dr <= 6 && dc >= 0 && dc <= 6 &&
                (dr === 0 || dr === 6 || dc === 0 || dc === 6 || (dr >= 2 && dr <= 4 && dc >= 2 && dc <= 4));
              setFunc(r + dr, c + dc, on ? 1 : 0);
            }
          }
        }
        drawFinder(0, 0); drawFinder(0, size - 7); drawFinder(size - 7, 0);
        for (var t = 8; t < size - 8; t++) {
          setFunc(6, t, t % 2 === 0 ? 1 : 0);
          setFunc(t, 6, t % 2 === 0 ? 1 : 0);
        }
        if (ver >= 2) {
          var step = Math.floor((size - 13) / (Math.floor(ver / 7) + 1));
          var pos = [6];
          for (var ap = size - 7; ap > 6; ap -= step) pos.splice(1, 0, ap);
          for (var ai = 0; ai < pos.length; ai++) {
            for (var aj = 0; aj < pos.length; aj++) {
              var ar = pos[ai], ac = pos[aj];
              if ((ar === 6 && ac === 6) || (ar === 6 && ac === size - 7) || (ar === size - 7 && ac === 6)) continue;
              for (var dr2 = -2; dr2 <= 2; dr2++) {
                for (var dc2 = -2; dc2 <= 2; dc2++) {
                  var on2 = Math.abs(dr2) === 2 || Math.abs(dc2) === 2 || (dr2 === 0 && dc2 === 0);
                  setFunc(ar + dr2, ac + dc2, on2 ? 1 : 0);
                }
              }
            }
          }
        }
        for (var f = 0; f < 9; f++) { setFunc(8, f, 0); setFunc(f, 8, 0); }
        for (var f2 = 0; f2 < 8; f2++) { setFunc(8, size - 1 - f2, 0); setFunc(size - 1 - f2, 8, 0); }
        setFunc(size - 8, 8, 1);
        if (ver >= 7) {
          var vb = ver << 12, vg = vb;
          for (var vi = 17; vi >= 12; vi--) if ((vg >>> vi) & 1) vg ^= 0x1f25 << (vi - 12);
          var vbits = vb | vg;
          for (var vk = 0; vk < 18; vk++) {
            var bitv = (vbits >>> vk) & 1;
            setFunc(Math.floor(vk / 3), size - 11 + (vk % 3), bitv);
            setFunc(size - 11 + (vk % 3), Math.floor(vk / 3), bitv);
          }
        }

        var bitIdx = 0, up = true;
        for (var col = size - 1; col >= 1; col -= 2) {
          if (col === 6) col--;
          for (var step2 = 0; step2 < size; step2++) {
            var row = up ? (size - 1 - step2) : step2;
            for (var dx = 0; dx < 2; dx++) {
              var cc = col - dx;
              if (!isFunc[row][cc]) {
                var sb = stream[bitIdx >>> 3] || 0;
                var bit = (sb >>> (7 - (bitIdx & 7))) & 1;
                bitIdx++;
                if ((row + cc) % 2 === 0) bit ^= 1;
                mod[row][cc] = bit;
              }
            }
          }
          up = !up;
        }

        var fmt = (1 << 3) | 0; // ECC L
        var fg = fmt << 10;
        for (var fi = 14; fi >= 10; fi--) if ((fg >>> fi) & 1) fg ^= 0x537 << (fi - 10);
        var fbits = ((fmt << 10) | fg) ^ 0x5412;
        var fCoords1 = [[8,0],[8,1],[8,2],[8,3],[8,4],[8,5],[8,7],[8,8],[7,8],[5,8],[4,8],[3,8],[2,8],[1,8],[0,8]];
        var fCoords2 = [[size-1,8],[size-2,8],[size-3,8],[size-4,8],[size-5,8],[size-6,8],[size-7,8],[8,size-8],[8,size-7],[8,size-6],[8,size-5],[8,size-4],[8,size-3],[8,size-2],[8,size-1]];
        for (var fk = 0; fk < 15; fk++) {
          var bval = (fbits >>> fk) & 1;
          mod[fCoords1[fk][0]][fCoords1[fk][1]] = bval;
          mod[fCoords2[fk][0]][fCoords2[fk][1]] = bval;
        }

        var quiet = 4, total = size + quiet * 2;
        var scale = Math.max(2, Math.floor(px / total));
        var dim = total * scale;
        var canvas = document.createElement("canvas");
        canvas.width = dim; canvas.height = dim;
        var ctx = canvas.getContext("2d");
        ctx.fillStyle = "#ffffff"; ctx.fillRect(0, 0, dim, dim);
        ctx.fillStyle = "#000000";
        for (var rr = 0; rr < size; rr++) {
          for (var cc2 = 0; cc2 < size; cc2++) {
            if (mod[rr][cc2]) ctx.fillRect((cc2 + quiet) * scale, (rr + quiet) * scale, scale, scale);
          }
        }
        return canvas;
      }

      function renderRealQR(targetCanvas, text) {
        if (!targetCanvas) return;
        var val = String(text || "").trim();
        if (!val) return;
        var generated = makeSubQRCanvas(val, 248);
        targetCanvas.width = generated.width;
        targetCanvas.height = generated.height;
        var ctx = targetCanvas.getContext("2d");
        if (ctx) {
          ctx.clearRect(0, 0, targetCanvas.width, targetCanvas.height);
          ctx.drawImage(generated, 0, 0);
        }
      }

      function openQRModal(title, value) {
        var modal = document.getElementById("qrModal");
        var titleEl = document.getElementById("qrTitle");
        var subEl = document.getElementById("qrSubtitle");
        var canvas = document.getElementById("qrImg");
        if (!modal || !canvas) return;
        titleEl.textContent = title || "QR Code";
        subEl.textContent = value || "";
        renderRealQR(canvas, value || "");
        modal.classList.add("open");
      }

      var rawPayload = readRawPayload();
      var links = decodeSubscriptionBody(rawPayload);

      var countEl = document.getElementById("cfgCount");
      var listEl = document.getElementById("cfgList");
      var rawOutEl = document.getElementById("rawOutput");

      if (rawOutEl) {
        rawOutEl.textContent = rawPayload;
      }
      if (countEl) {
        countEl.textContent = String(links.length);
      }

      if (listEl) {
        listEl.innerHTML = "";
        if (links.length === 0) {
          var emptyDiv = document.createElement("div");
          emptyDiv.style.color = "var(--muted)";
          emptyDiv.textContent = "No share links found in subscription payload.";
          listEl.appendChild(emptyDiv);
        } else {
          links.forEach(function (uri, idx) {
            var item = document.createElement("div");
            item.className = "cfg-item";

            var top = document.createElement("div");
            top.className = "cfg-top";

            var nameEl = document.createElement("div");
            nameEl.className = "cfg-name";
            nameEl.textContent = extractConfigLabel(uri, idx);

            var actions = document.createElement("div");
            actions.className = "cfg-actions";

            if (isWireGuardConf(uri)) {
              var dlBtn = document.createElement("button");
              dlBtn.type = "button";
              dlBtn.className = "primary";
              dlBtn.textContent = "Download .conf";
              dlBtn.addEventListener("click", function () {
                downloadWireGuardConf(uri, "");
              });
              actions.appendChild(dlBtn);
            }

            var copyBtn = document.createElement("button");
            copyBtn.type = "button";
            copyBtn.textContent = "Copy";
            copyBtn.addEventListener("click", function () {
              copyText(uri, "Config copied");
            });

            var qrBtn = document.createElement("button");
            qrBtn.type = "button";
            qrBtn.textContent = "QR";
            qrBtn.addEventListener("click", function () {
              openQRModal(extractConfigLabel(uri, idx), uri);
            });

            actions.appendChild(copyBtn);
            actions.appendChild(qrBtn);

            top.appendChild(nameEl);
            top.appendChild(actions);

            var uriEl = document.createElement("div");
            uriEl.className = "cfg-uri";
            uriEl.textContent = uri;

            item.appendChild(top);
            item.appendChild(uriEl);
            listEl.appendChild(item);
          });
        }
      }

      var wgLink = links.find(function (u) { return isWireGuardConf(u); });
      var downloadConfBtn = document.getElementById("downloadConfBtn");
      if (downloadConfBtn && wgLink) {
        downloadConfBtn.style.display = "inline-flex";
        downloadConfBtn.addEventListener("click", function () {
          downloadWireGuardConf(wgLink, "");
        });
      }

      var copySubBtn = document.getElementById("copySubBtn");
      if (copySubBtn) {
        copySubBtn.addEventListener("click", function () {
          var inp = document.getElementById("subUrlInput");
          copyText(inp ? inp.value : "", "Subscription URL copied");
        });
      }

      var copyAllBtn = document.getElementById("copyAllBtn");
      if (copyAllBtn) {
        copyAllBtn.addEventListener("click", function () {
          if (!links.length) {
            showToast("No configs to copy");
            return;
          }
          copyText(links.join("\n"), "All configs copied");
        });
      }

      var subQrBtn = document.getElementById("subQrBtn");
      if (subQrBtn) {
        subQrBtn.addEventListener("click", function () {
          var inp = document.getElementById("subUrlInput");
          var targetVal = (links && links.length > 0) ? links[0] : (inp ? inp.value : "");
          var targetTitle = (links && links.length > 0) ? extractConfigLabel(links[0], 0) : "Config QR";
          openQRModal(targetTitle, targetVal);
        });
      }

      var toggleRawBtn = document.getElementById("toggleRawBtn");
      var rawSection = document.getElementById("rawSection");
      if (toggleRawBtn && rawSection) {
        toggleRawBtn.addEventListener("click", function () {
          var isHidden = rawSection.style.display === "none" || !rawSection.style.display;
          rawSection.style.display = isHidden ? "block" : "none";
        });
      }

      var closeQrBtn = document.getElementById("closeQrBtn");
      var qrModal = document.getElementById("qrModal");
      if (closeQrBtn && qrModal) {
        closeQrBtn.addEventListener("click", function () {
          qrModal.classList.remove("open");
        });
        qrModal.addEventListener("click", function (e) {
          if (e.target === qrModal) {
            qrModal.classList.remove("open");
          }
        });
      }
    })();
  </script>
<style>
  .fap-smart-wrap {
    width: 100%;
    max-width: 100%;
    margin: 14px 0 18px;
    padding: 0;
    font-family: inherit;
    box-sizing: border-box;
  }
  .fap-smart-card {
    background: rgba(15, 23, 42, 0.58);
    border: 1px solid rgba(255, 255, 255, 0.10);
    border-radius: 18px;
    padding: 16px;
    margin-bottom: 12px;
    backdrop-filter: blur(12px);
    -webkit-backdrop-filter: blur(12px);
    box-sizing: border-box;
  }
  .fap-donut-row {
    display: flex;
    align-items: center;
    gap: 18px;
    flex-wrap: wrap;
  }
  .fap-donut-box {
    position: relative;
    width: 106px;
    height: 106px;
    flex-shrink: 0;
  }
  .fap-donut-box svg {
    width: 106px;
    height: 106px;
    transform: rotate(-90deg);
  }
  .fap-donut-center {
    position: absolute;
    inset: 0;
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    text-align: center;
  }
  .fap-donut-pct {
    font-size: 20px;
    font-weight: 800;
    color: #f8fafc;
    line-height: 1.1;
  }
  .fap-donut-sub {
    font-size: 10px;
    text-transform: uppercase;
    letter-spacing: 0.6px;
    color: #94a3b8;
    margin-top: 2px;
  }
  .fap-donut-meta {
    flex: 1;
    min-width: 170px;
    font-size: 13px;
    color: #cbd5e1;
    line-height: 1.75;
  }
  .fap-donut-meta strong { color: #f8fafc; }
  .fap-apps-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    margin-bottom: 10px;
  }
  .fap-apps-title {
    font-size: 13px;
    font-weight: 700;
    color: #e2e8f0;
  }
  .fap-os-pill {
    font-size: 11px;
    font-weight: 600;
    padding: 3px 9px;
    border-radius: 999px;
    background: rgba(56, 189, 248, 0.15);
    color: #38bdf8;
  }
  .fap-apps-strip {
    display: flex;
    gap: 8px;
    overflow-x: auto;
    padding: 2px 2px 8px;
    margin-bottom: 10px;
    scrollbar-width: none;
  }
  .fap-apps-strip::-webkit-scrollbar { display: none; }
  .fap-app-chip {
    flex-shrink: 0;
    padding: 8px 14px;
    border-radius: 999px;
    font-size: 12px;
    font-weight: 600;
    color: #94a3b8;
    background: rgba(255, 255, 255, 0.05);
    border: 1px solid rgba(255, 255, 255, 0.10);
    cursor: pointer;
    font-family: inherit;
    transition: transform 0.15s ease, background 0.15s ease, color 0.15s ease;
  }
  .fap-app-chip:hover { color: #f8fafc; }
  .fap-app-chip.active {
    color: #0f172a;
    background: linear-gradient(135deg, #ffc65c, #ff4b3e);
    border-color: transparent;
    box-shadow: 0 6px 18px -6px rgba(255, 90, 60, 0.55);
  }
  .fap-main-actions {
    display: grid;
    grid-template-columns: 1.4fr 1fr;
    gap: 8px;
  }
  @media (max-width: 440px) {
    .fap-main-actions { grid-template-columns: 1fr; }
  }
  .fap-action-btn {
    text-decoration: none;
    border-radius: 12px;
    padding: 12px 14px;
    font-size: 13px;
    font-weight: 700;
    display: flex;
    align-items: center;
    justify-content: center;
    gap: 7px;
    cursor: pointer;
    border: 0;
    font-family: inherit;
    transition: transform 0.12s ease, opacity 0.12s ease;
  }
  .fap-action-btn:active { transform: scale(0.97); }
  .fap-action-primary {
    color: #0f172a;
    background: linear-gradient(135deg, #ffc65c, #ff4b3e);
  }
  .fap-action-secondary {
    color: #f8fafc;
    background: rgba(255, 255, 255, 0.06);
    border: 1px solid rgba(255, 255, 255, 0.12);
  }
</style>
<script nonce="{{.CSPNonce}}">
/* === FAP_SMART_SUB_ENHANCER === */
(function () {
  var NAME = "FastAsian";
  var enc = encodeURIComponent;

  function detectOS() {
    var ua = navigator.userAgent || "";
    if (/iPhone|iPad|iPod/i.test(ua) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1)) return "iOS";
    if (/android/i.test(ua)) return "Android";
    if (/Windows/i.test(ua)) return "Windows";
    if (/Macintosh|Mac OS X/i.test(ua)) return "macOS";
    if (/Linux/i.test(ua)) return "Linux";
    return "All Devices";
  }

  function parseBytes(str) {
    var m = String(str || "").match(/([\d.]+)\s*(B|KB|MB|GB|TB)/i);
    if (!m) return 0;
    var val = parseFloat(m[1]) || 0;
    var u = m[2].toUpperCase();
    var mult = { B: 1, KB: 1024, MB: 1048576, GB: 1073741824, TB: 1099511627776 };
    return val * (mult[u] || 1);
  }

  function fmtBytes(b) {
    if (!b || b <= 0) return "0 B";
    var units = ["B", "KB", "MB", "GB", "TB"];
    var i = Math.min(Math.floor(Math.log(b) / Math.log(1024)), units.length - 1);
    return (b / Math.pow(1024, i)).toFixed(i === 0 ? 0 : 2) + " " + units[i];
  }

  function safeB64(str) {
    try { return btoa(unescape(encodeURIComponent(str))); } catch (e) { return btoa(str); }
  }

  function getSubUrl() {
    return window.location.href.split("#")[0];
  }

  function readUsedTotal() {
    var text = (document.body.innerText || "").replace(/\s+/g, " ");
    var m = text.match(/Used\s*\/\s*Total\s*([\d.]+\s*(?:B|KB|MB|GB|TB))\s*\/\s*(Unlimited|[\d.]+\s*(?:B|KB|MB|GB|TB))/i);
    if (m) {
      var usedStr = m[1].trim();
      var totalStr = m[2].trim();
      var isUnlimited = /unlimited/i.test(totalStr);
      return {
        found: true,
        usedB: parseBytes(usedStr),
        totalB: isUnlimited ? 0 : parseBytes(totalStr),
        usedStr: usedStr,
        totalStr: totalStr,
        isUnlimited: isUnlimited
      };
    }
    return { found: false };
  }

  function init() {
    if (document.getElementById("fap-smart-sub-wrap")) return;

    var subUrl = getSubUrl();
    var os = detectOS();
    var quota = readUsedTotal();

    var r = 44;
    var c = 2 * Math.PI * r;
    var donutHtml = "";

    if (quota.found) {
      var pct = quota.isUnlimited ? 100 : Math.min(100, Math.max(0, Math.round((quota.usedB / (quota.totalB || 1)) * 100)));
      var offset = quota.isUnlimited ? 0 : (c - (pct / 100) * c);
      var ringColor = quota.isUnlimited ? "#22c55e" : (pct >= 90 ? "#ef4444" : (pct >= 70 ? "#f59e0b" : "#22c55e"));
      var centerMain = quota.isUnlimited ? "∞" : (pct + "%");
      var centerSub = quota.isUnlimited ? "Unlimited" : "Used";
      var remStr = quota.isUnlimited ? "Unlimited" : fmtBytes(Math.max(0, quota.totalB - quota.usedB));

      donutHtml =
        '<div class="fap-smart-card">' +
          '<div class="fap-donut-row">' +
            '<div class="fap-donut-box">' +
              '<svg viewBox="0 0 104 104">' +
                '<circle cx="52" cy="52" r="' + r + '" fill="none" stroke="rgba(255,255,255,0.10)" stroke-width="10"/>' +
                '<circle cx="52" cy="52" r="' + r + '" fill="none" stroke="' + ringColor + '" stroke-width="10" stroke-linecap="round" stroke-dasharray="' + c.toFixed(2) + '" stroke-dashoffset="' + offset.toFixed(2) + '"/>' +
              '</svg>' +
              '<div class="fap-donut-center">' +
                '<div class="fap-donut-pct">' + centerMain + '</div>' +
                '<div class="fap-donut-sub">' + centerSub + '</div>' +
              '</div>' +
            '</div>' +
            '<div class="fap-donut-meta">' +
              '<div>Used: <strong>' + quota.usedStr + '</strong></div>' +
              '<div>Total: <strong>' + quota.totalStr + '</strong></div>' +
              '<div>Remaining: <strong style="color:' + ringColor + ';">' + remStr + '</strong></div>' +
            '</div>' +
          '</div>' +
        '</div>';
    }

    var APPS = [
      { id: "fastasian",    name: "FastAsian",    url: function (u) { return "fastasian://install-sub?url=" + enc(u) + "&name=" + enc(NAME); } },
      { id: "v2rayng",      name: "v2rayNG",      url: function (u) { return "v2rayng://install-sub?url=" + enc(u) + "&name=" + enc(NAME); } },
      { id: "v2rayn",       name: "v2rayN",       url: function (u) { return "v2rayn://install-sub?url=" + enc(u) + "&name=" + enc(NAME); } },
      { id: "hiddify",      name: "Hiddify",      url: function (u) { return "hiddify://import/" + u + "#" + enc(NAME); } },
      { id: "streisand",    name: "Streisand",    url: function (u) { return "streisand://import/" + u; } },
      { id: "shadowrocket", name: "Shadowrocket", url: function (u) { return "sub://" + safeB64(u) + "#" + enc(NAME); } },
      { id: "v2box",        name: "V2Box",        url: function (u) { return "v2box://install-sub?url=" + enc(u) + "&name=" + enc(NAME); } },
      { id: "nekobox",      name: "NekoBox",      url: function (u) { return "sn://subscription?url=" + enc(u) + "&name=" + enc(NAME); } },
      { id: "happ",         name: "Happ",         url: function (u) { return "happ://add/" + u; } },
      { id: "singbox",      name: "sing-box",     url: function (u) { return "sing-box://import-remote-profile?url=" + enc(u) + "#" + enc(NAME); } },
      { id: "clash",        name: "Clash",        url: function (u) { return "clash://install-config?url=" + enc(u) + "&name=" + enc(NAME); } },
      { id: "karing",       name: "Karing",       url: function (u) { return "karing://install-config?url=" + enc(u) + "&name=" + enc(NAME); } }
    ];

    var cur = os === "iOS" ? "streisand" : (os === "Windows" ? "v2rayn" : "v2rayng");
    try {
      var saved = localStorage.getItem("fa_app");
      if (saved && APPS.some(function (a) { return a.id === saved; })) cur = saved;
    } catch (_) {}

    var wrap = document.createElement("div");
    wrap.id = "fap-smart-sub-wrap";
    wrap.className = "fap-smart-wrap";
    wrap.innerHTML =
      donutHtml +
      '<div class="fap-smart-card">' +
        '<div class="fap-apps-head">' +
          '<div class="fap-apps-title">Choose your app</div>' +
          '<span class="fap-os-pill">' + os + '</span>' +
        '</div>' +
        '<div class="fap-apps-strip" id="fap-apps-strip"></div>' +
        '<div class="fap-main-actions">' +
          '<a class="fap-action-btn fap-action-primary" id="fap-add-btn" href="#">Add to v2rayNG</a>' +
          '<button type="button" class="fap-action-btn fap-action-secondary" id="fap-copy-sub-btn">Copy Link</button>' +
        '</div>' +
      '</div>';

    // Insert cleanly right BEFORE "Decoded Configs" section inside the main card
    var target = null;
    var allEls = document.querySelectorAll("h1, h2, h3, h4, div, section, p");
    for (var i = 0; i < allEls.length; i++) {
      var el = allEls[i];
      if (el.children.length <= 2 && /Decoded Configs/i.test(el.textContent || "")) {
        target = el;
        break;
      }
    }
    if (target && target.parentNode) {
      target.parentNode.insertBefore(wrap, target);
    } else {
      var main = document.querySelector("main, .container, .card, .wrap") || document.body;
      main.appendChild(wrap);
    }

    var strip = document.getElementById("fap-apps-strip");
    var addBtn = document.getElementById("fap-add-btn");
    var copyBtn = document.getElementById("fap-copy-sub-btn");

    function renderApps() {
      strip.innerHTML = "";
      APPS.forEach(function (a) {
        var b = document.createElement("button");
        b.type = "button";
        b.className = "fap-app-chip" + (a.id === cur ? " active" : "");
        b.textContent = a.name;
        b.onclick = function () {
          cur = a.id;
          try { localStorage.setItem("fa_app", cur); } catch (_) {}
          renderApps();
        };
        strip.appendChild(b);
      });
      var app = APPS.find(function (a) { return a.id === cur; }) || APPS[0];
      addBtn.href = app.url(subUrl);
      addBtn.textContent = "Add to " + app.name;
      var activeEl = strip.querySelector(".fap-app-chip.active");
      if (activeEl && activeEl.scrollIntoView) {
        activeEl.scrollIntoView({ inline: "center", block: "nearest" });
      }
    }

    renderApps();

    copyBtn.onclick = function () {
      if (navigator.clipboard && window.isSecureContext) {
        navigator.clipboard.writeText(subUrl);
      } else {
        var ta = document.createElement("textarea");
        ta.value = subUrl;
        document.body.appendChild(ta);
        ta.select();
        document.execCommand("copy");
        ta.remove();
      }
      copyBtn.textContent = "Copied ✓";
      setTimeout(function () { copyBtn.textContent = "Copy Link"; }, 1800);
    };
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();
</script>
</body>
</html>`))

func renderSubStatusPage(w http.ResponseWriter, r *http.Request, data subStatusPageData) {
	_ = r
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	data.CSPNonce = cspNonceFromContext(r.Context())
	if err := subStatusTemplate.Execute(w, data); err != nil {
		http.Error(w, "failed to render subscription page", http.StatusInternalServerError)
	}
}

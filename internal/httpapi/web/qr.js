// Minimal ISO/IEC 18004 QR Code encoder (Byte mode, ECC M, Versions 1..10)
(function (global) {
  'use strict';

  const EXP = new Uint8Array(512), LOG = new Uint8Array(256);
  for (let i = 0, x = 1; i < 255; i++, x = (x << 1) ^ (x & 128 ? 0x11d : 0)) { EXP[i] = EXP[i + 255] = x; LOG[x] = i; }
  const ECC_M = [null,[16,10,1,16,0,0],[28,16,1,28,0,0],[44,26,1,44,0,0],[64,18,2,32,0,0],[86,24,2,43,0,0],[108,16,4,27,0,0],[124,18,4,31,0,0],[154,22,2,38,2,39],[182,22,3,36,2,37],[216,26,4,43,1,44]];
  const ALIGN = [[],[],[6,18],[6,22],[6,26],[6,30],[6,34],[6,22,38],[6,24,42],[6,26,46],[6,28,50]];
  const VER_BITS = { 7: 0x07c94, 8: 0x085bc, 9: 0x09a99, 10: 0x0a4d3 };
  const MASKS = [(r,c)=>(r+c)%2===0,(r)=>r%2===0,(_,c)=>c%3===0,(r,c)=>(r+c)%3===0,(r,c)=>((r>>1)+Math.floor(c/3))%2===0,(r,c)=>(r*c)%2+(r*c)%3===0,(r,c)=>((r*c)%2+(r*c)%3)%2===0,(r,c)=>((r+c)%2+(r*c)%3)%2===0];
  const mul = (a, b) => (a && b ? EXP[LOG[a] + LOG[b]] : 0);

  function rsEncode(data, ecLen) {
    let poly = [1];
    for (let i = 0; i < ecLen; i++) {
      const next = new Array(poly.length + 1).fill(0);
      for (let j = 0; j < poly.length; j++) { next[j] ^= poly[j]; next[j + 1] ^= mul(poly[j], EXP[i]); }
      poly = next;
    }
    const rem = new Uint8Array(ecLen);
    for (let i = 0; i < data.length; i++) {
      const f = data[i] ^ rem[0];
      rem.copyWithin(0, 1); rem[ecLen - 1] = 0;
      for (let j = 0; j < ecLen; j++) rem[j] ^= mul(poly[j + 1], f);
    }
    return rem;
  }

  function encodeData(bytes) {
    const ver = ECC_M.findIndex((cfg, v) => cfg && 4 + (v <= 9 ? 8 : 16) + bytes.length * 8 <= cfg[0] * 8);
    if (ver < 1) throw new Error('Text too long for QR');
    const [totalData, ecLen, g1, g1d, g2, g2d] = ECC_M[ver], bits = [];
    const push = (val, len) => { for (let i = len - 1; i >= 0; i--) bits.push((val >>> i) & 1); };
    push(4, 4); push(bytes.length, ver <= 9 ? 8 : 16);
    for (const b of bytes) push(b, 8);
    const maxBits = totalData * 8;
    push(0, Math.min(4, maxBits - bits.length));
    while (bits.length % 8) bits.push(0);
    for (let p = 0; bits.length < maxBits; p++) push(p % 2 ? 0x11 : 0xec, 8);

    const cw = new Uint8Array(totalData);
    for (let i = 0; i < totalData; i++) for (let b = 0; b < 8; b++) cw[i] = (cw[i] << 1) | bits[i * 8 + b];
    const blocks = [], ecs = [];
    for (let off = 0, i = 0; i < g1 + g2; i++) {
      const len = i < g1 ? g1d : g2d, sl = cw.slice(off, off + len);
      blocks.push(sl); ecs.push(rsEncode(sl, ecLen)); off += len;
    }
    const seq = [];
    for (let i = 0; i < Math.max(g1d, g2d); i++) for (const b of blocks) if (i < b.length) seq.push(b[i]);
    for (let i = 0; i < ecLen; i++) for (const e of ecs) seq.push(e[i]);
    const out = [];
    for (const v of seq) for (let b = 7; b >= 0; b--) out.push((v >>> b) & 1);
    for (let i = 0; i < (ver >= 2 && ver <= 6 ? 7 : 0); i++) out.push(0);
    return { ver, bits: out };
  }

  function buildMatrix(ver, bits) {
    const size = ver * 4 + 17, mod = Array.from({ length: size }, () => new Int8Array(size).fill(-1)), func = Array.from({ length: size }, () => new Uint8Array(size));
    const setF = (r, c, v) => { if (r >= 0 && r < size && c >= 0 && c < size) { mod[r][c] = v ? 1 : 0; func[r][c] = 1; } };
    for (const [top, left] of [[0, 0], [0, size - 7], [size - 7, 0]])
      for (let r = -1; r <= 7; r++) for (let c = -1; c <= 7; c++)
        setF(top + r, left + c, r >= 0 && r <= 6 && c >= 0 && c <= 6 && (r === 0 || r === 6 || c === 0 || c === 6 || (r >= 2 && r <= 4 && c >= 2 && c <= 4)));
    for (let i = 8; i < size - 8; i++) { setF(6, i, i % 2 === 0); setF(i, 6, i % 2 === 0); }
    for (const r of ALIGN[ver]) for (const c of ALIGN[ver]) if (!func[r][c])
      for (let dr = -2; dr <= 2; dr++) for (let dc = -2; dc <= 2; dc++) setF(r + dr, c + dc, Math.abs(dr) === 2 || Math.abs(dc) === 2 || (!dr && !dc));
    for (let i = 0; i <= 8; i++) if (i !== 6) { setF(8, i, 0); setF(i, 8, 0); }
    for (let i = 0; i < 8; i++) setF(8, size - 1 - i, 0);
    for (let i = 0; i < 7; i++) setF(size - 1 - i, 8, 0);
    setF(size - 8, 8, 1);
    if (ver >= 7) for (let i = 0; i < 18; i++) { const bit = (VER_BITS[ver] >>> i) & 1, a = Math.floor(i / 3), b = i % 3; setF(size - 11 + b, a, bit); setF(a, size - 11 + b, bit); }
    for (let idx = 0, up = true, col = size - 1; col >= 1; col -= 2, up = !up) {
      if (col === 6) col = 5;
      for (let step = 0; step < size; step++) { const row = up ? size - 1 - step : step; for (let dc = 0; dc < 2; dc++) if (!func[row][col - dc]) mod[row][col - dc] = idx < bits.length ? bits[idx++] : 0; }
    }
    let best = null, bestScore = Infinity;
    for (let m = 0; m < 8; m++) {
      let rem = m << 10; for (let i = 4; i >= 0; i--) if ((rem >>> (i + 10)) & 1) rem ^= 0x537 << i;
      const fb = ((m << 10) | rem) ^ 0x5412, g = mod.map((r) => Int8Array.from(r)), pred = MASKS[m];
      for (let r = 0; r < size; r++) for (let c = 0; c < size; c++) if (!func[r][c] && pred(r, c)) g[r][c] ^= 1;
      for (let i = 0; i < 6; i++) g[8][i] = (fb >>> i) & 1;
      g[8][7] = (fb >>> 6) & 1; g[8][8] = (fb >>> 7) & 1; g[7][8] = (fb >>> 8) & 1;
      for (let i = 9; i < 15; i++) g[14 - i][8] = (fb >>> i) & 1;
      for (let i = 0; i < 8; i++) g[8][size - 1 - i] = (fb >>> i) & 1;
      for (let i = 8; i < 15; i++) g[size - 15 + i][8] = (fb >>> i) & 1;
      g[size - 8][8] = 1;
      let score = 0, dark = 0;
      for (let a = 0; a < size; a++) {
        let pr = -1, rr = 0, pc = -1, rc = 0;
        for (let b = 0; b < size; b++) {
          const vr = g[a][b], vc = g[b][a]; dark += vr;
          rr = vr === pr ? rr + 1 : 1; pr = vr; if (rr === 5) score += 3; else if (rr > 5) score += 1;
          rc = vc === pc ? rc + 1 : 1; pc = vc; if (rc === 5) score += 3; else if (rc > 5) score += 1;
          if (a < size - 1 && b < size - 1 && vr === g[a + 1][b] && vr === g[a][b + 1] && vr === g[a + 1][b + 1]) score += 3;
          if (b <= size - 11) for (const get of [(k) => g[a][b + k], (k) => g[b + k][a]])
            if ((get(0)===1 && get(1)===0 && get(2)===1 && get(3)===1 && get(4)===1 && get(5)===0 && get(6)===1 && !get(7) && !get(8) && !get(9) && !get(10)) ||
                (!get(0) && !get(1) && !get(2) && !get(3) && get(4)===1 && get(5)===0 && get(6)===1 && get(7)===1 && get(8)===1 && get(9)===0 && get(10)===1)) score += 40;
        }
      }
      score += Math.floor(Math.abs(Math.floor((dark * 100) / (size * size)) - 50) / 5) * 10;
      if (score < bestScore) { bestScore = score; best = g; }
    }
    return best;
  }

  global.renderQRCodeCanvas = function (canvas, text, sizePx) {
    const { ver, bits } = encodeData(new TextEncoder().encode(text));
    const matrix = buildMatrix(ver, bits), n = matrix.length, q = 2, scale = Math.max(4, Math.floor((sizePx || 200) / (n + q * 2))), dim = (n + q * 2) * scale;
    canvas.width = canvas.height = dim;
    const ctx = canvas.getContext('2d');
    ctx.fillStyle = '#ffffff'; ctx.fillRect(0, 0, dim, dim); ctx.fillStyle = '#0f172a';
    for (let r = 0; r < n; r++) for (let c = 0; c < n; c++) if (matrix[r][c]) ctx.fillRect((c + q) * scale, (r + q) * scale, scale, scale);
  };
})(window);

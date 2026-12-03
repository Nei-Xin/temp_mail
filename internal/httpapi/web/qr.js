// Minimal ISO/IEC 18004 QR Code encoder (Byte mode, ECC Level M, Versions 1..10)
(function (global) {
  'use strict';

  const EXP = new Uint8Array(512);
  const LOG = new Uint8Array(256);
  for (let i = 0, x = 1; i < 255; i++) {
    EXP[i] = x;
    EXP[i + 255] = x;
    LOG[x] = i;
    x <<= 1;
    if (x & 0x100) x ^= 0x11d;
  }

  // [version]: [dataCodewords, ecPerBlock, g1Blocks, g1Data, g2Blocks, g2Data]
  const ECC_M = {
    1:  [16, 10, 1, 16, 0, 0],
    2:  [28, 16, 1, 28, 0, 0],
    3:  [44, 26, 1, 44, 0, 0],
    4:  [64, 18, 2, 32, 0, 0],
    5:  [86, 24, 2, 43, 0, 0],
    6:  [108, 16, 4, 27, 0, 0],
    7:  [124, 18, 4, 31, 0, 0],
    8:  [154, 22, 2, 38, 2, 39],
    9:  [182, 22, 3, 36, 2, 37],
    10: [216, 26, 4, 43, 1, 44],
  };

  const ALIGN = {
    1: [], 2: [6, 18], 3: [6, 22], 4: [6, 26], 5: [6, 30],
    6: [6, 34], 7: [6, 22, 38], 8: [6, 24, 42], 9: [6, 26, 46], 10: [6, 28, 50],
  };

  const VERSION_BITS = { 7: 0x07c94, 8: 0x085bc, 9: 0x09a99, 10: 0x0a4d3 };

  function gfMul(a, b) {
    return a === 0 || b === 0 ? 0 : EXP[LOG[a] + LOG[b]];
  }

  function rsGenerator(degree) {
    let poly = [1];
    for (let i = 0; i < degree; i++) {
      const next = new Array(poly.length + 1).fill(0);
      const root = EXP[i];
      for (let j = 0; j < poly.length; j++) {
        next[j] ^= poly[j];
        next[j + 1] ^= gfMul(poly[j], root);
      }
      poly = next;
    }
    return poly;
  }

  function rsEncode(data, ecLen) {
    const gen = rsGenerator(ecLen);
    const rem = new Uint8Array(ecLen);
    for (let i = 0; i < data.length; i++) {
      const factor = data[i] ^ rem[0];
      rem.copyWithin(0, 1);
      rem[ecLen - 1] = 0;
      for (let j = 0; j < ecLen; j++) {
        rem[j] ^= gfMul(gen[j + 1], factor);
      }
    }
    return rem;
  }

  function encodeData(bytes) {
    let ver = 0;
    for (let v = 1; v <= 10; v++) {
      const capBits = ECC_M[v][0] * 8;
      const ccBits = v <= 9 ? 8 : 16;
      if (4 + ccBits + bytes.length * 8 <= capBits) {
        ver = v;
        break;
      }
    }
    if (!ver) throw new Error('Text too long for QR');

    const [totalData, ecLen, g1, g1d, g2, g2d] = ECC_M[ver];
    const bits = [];
    const pushBits = (val, len) => {
      for (let i = len - 1; i >= 0; i--) bits.push((val >>> i) & 1);
    };

    pushBits(0b0100, 4); // Byte mode
    pushBits(bytes.length, ver <= 9 ? 8 : 16);
    for (const b of bytes) pushBits(b, 8);

    const maxBits = totalData * 8;
    const term = Math.min(4, maxBits - bits.length);
    pushBits(0, term);
    while (bits.length % 8 !== 0) bits.push(0);

    const pads = [0xec, 0x11];
    let padIdx = 0;
    while (bits.length < maxBits) {
      pushBits(pads[padIdx % 2], 8);
      padIdx++;
    }

    const codewords = new Uint8Array(totalData);
    for (let i = 0; i < totalData; i++) {
      let val = 0;
      for (let b = 0; b < 8; b++) val = (val << 1) | bits[i * 8 + b];
      codewords[i] = val;
    }

    const blocks = [];
    const ecs = [];
    let offset = 0;
    for (let i = 0; i < g1; i++) {
      const slice = codewords.slice(offset, offset + g1d);
      blocks.push(slice);
      ecs.push(rsEncode(slice, ecLen));
      offset += g1d;
    }
    for (let i = 0; i < g2; i++) {
      const slice = codewords.slice(offset, offset + g2d);
      blocks.push(slice);
      ecs.push(rsEncode(slice, ecLen));
      offset += g2d;
    }

    const interleaved = [];
    const maxBlockLen = Math.max(g1d, g2d);
    for (let i = 0; i < maxBlockLen; i++) {
      for (const blk of blocks) {
        if (i < blk.length) interleaved.push(blk[i]);
      }
    }
    for (let i = 0; i < ecLen; i++) {
      for (const ec of ecs) interleaved.push(ec[i]);
    }

    const outBits = [];
    for (const cw of interleaved) {
      for (let b = 7; b >= 0; b--) outBits.push((cw >>> b) & 1);
    }
    const remBits = ver >= 2 && ver <= 6 ? 7 : 0;
    for (let i = 0; i < remBits; i++) outBits.push(0);

    return { ver, bits: outBits };
  }

  function buildMatrix(ver, bits) {
    const size = ver * 4 + 17;
    const mod = Array.from({ length: size }, () => new Int8Array(size).fill(-1));
    const func = Array.from({ length: size }, () => new Uint8Array(size));

    function setFunc(r, c, v) {
      if (r >= 0 && r < size && c >= 0 && c < size) {
        mod[r][c] = v ? 1 : 0;
        func[r][c] = 1;
      }
    }

    function drawFinder(top, left) {
      for (let r = -1; r <= 7; r++) {
        for (let c = -1; c <= 7; c++) {
          const rr = top + r, cc = left + c;
          if (rr < 0 || rr >= size || cc < 0 || cc >= size) continue;
          const on = r >= 0 && r <= 6 && c >= 0 && c <= 6 &&
            (r === 0 || r === 6 || c === 0 || c === 6 || (r >= 2 && r <= 4 && c >= 2 && c <= 4));
          setFunc(rr, cc, on ? 1 : 0);
        }
      }
    }

    drawFinder(0, 0);
    drawFinder(0, size - 7);
    drawFinder(size - 7, 0);

    for (let i = 8; i < size - 8; i++) {
      setFunc(6, i, i % 2 === 0 ? 1 : 0);
      setFunc(i, 6, i % 2 === 0 ? 1 : 0);
    }

    const alignPos = ALIGN[ver];
    for (let i = 0; i < alignPos.length; i++) {
      for (let j = 0; j < alignPos.length; j++) {
        const r = alignPos[i], c = alignPos[j];
        if (func[r][c]) continue;
        for (let dr = -2; dr <= 2; dr++) {
          for (let dc = -2; dc <= 2; dc++) {
            const on = Math.abs(dr) === 2 || Math.abs(dc) === 2 || (dr === 0 && dc === 0);
            setFunc(r + dr, c + dc, on ? 1 : 0);
          }
        }
      }
    }

    // Reserve format info & dark module
    for (let i = 0; i <= 8; i++) {
      if (i !== 6) {
        setFunc(8, i, 0);
        setFunc(i, 8, 0);
      }
    }
    for (let i = 0; i < 8; i++) setFunc(8, size - 1 - i, 0);
    for (let i = 0; i < 7; i++) setFunc(size - 1 - i, 8, 0);
    setFunc(size - 8, 8, 1);

    if (ver >= 7) {
      const vb = VERSION_BITS[ver];
      for (let i = 0; i < 18; i++) {
        const bit = (vb >>> i) & 1;
        const a = Math.floor(i / 3), b = i % 3;
        setFunc(size - 11 + b, a, bit);
        setFunc(a, size - 11 + b, bit);
      }
    }

    // Place data bits
    let idx = 0;
    let upward = true;
    for (let col = size - 1; col >= 1; col -= 2) {
      if (col === 6) col = 5;
      for (let step = 0; step < size; step++) {
        const row = upward ? size - 1 - step : step;
        for (let dc = 0; dc < 2; dc++) {
          const c = col - dc;
          if (!func[row][c]) {
            mod[row][c] = idx < bits.length ? bits[idx++] : 0;
          }
        }
      }
      upward = !upward;
    }

    const maskPred = [
      (r, c) => (r + c) % 2 === 0,
      (r, c) => r % 2 === 0,
      (r, c) => c % 3 === 0,
      (r, c) => (r + c) % 3 === 0,
      (r, c) => (Math.floor(r / 2) + Math.floor(c / 3)) % 2 === 0,
      (r, c) => ((r * c) % 2 + (r * c) % 3) === 0,
      (r, c) => (((r * c) % 2 + (r * c) % 3) % 2) === 0,
      (r, c) => (((r + c) % 2 + (r * c) % 3) % 2) === 0,
    ];

    function formatBits(maskId) {
      const data = (0b00 << 3) | maskId; // ECC Level M = 00
      let rem = data << 10;
      for (let i = 4; i >= 0; i--) {
        if ((rem >>> (i + 10)) & 1) rem ^= 0x537 << i;
      }
      return ((data << 10) | rem) ^ 0x5412;
    }

    function applyMask(grid, maskId) {
      const out = grid.map((r) => Int8Array.from(r));
      const pred = maskPred[maskId];
      for (let r = 0; r < size; r++) {
        for (let c = 0; c < size; c++) {
          if (!func[r][c] && pred(r, c)) out[r][c] ^= 1;
        }
      }
      const fb = formatBits(maskId);
      for (let i = 0; i < 6; i++) out[8][i] = (fb >>> i) & 1;
      out[8][7] = (fb >>> 6) & 1;
      out[8][8] = (fb >>> 7) & 1;
      out[7][8] = (fb >>> 8) & 1;
      for (let i = 9; i < 15; i++) out[14 - i][8] = (fb >>> i) & 1;
      for (let i = 0; i < 8; i++) out[8][size - 1 - i] = (fb >>> i) & 1;
      for (let i = 8; i < 15; i++) out[size - 15 + i][8] = (fb >>> i) & 1;
      out[size - 8][8] = 1;
      return out;
    }

    function penalty(g) {
      let score = 0;
      const countRuns = (get) => {
        for (let a = 0; a < size; a++) {
          let prev = -1, run = 0;
          for (let b = 0; b < size; b++) {
            const v = get(a, b);
            if (v === prev) {
              run++;
              if (run === 5) score += 3;
              else if (run > 5) score += 1;
            } else {
              prev = v;
              run = 1;
            }
          }
        }
      };
      countRuns((r, c) => g[r][c]);
      countRuns((c, r) => g[r][c]);

      for (let r = 0; r < size - 1; r++) {
        for (let c = 0; c < size - 1; c++) {
          const v = g[r][c];
          if (v === g[r + 1][c] && v === g[r][c + 1] && v === g[r + 1][c + 1]) score += 3;
        }
      }

      const matchFinderPat = (arr) => {
        for (let i = 0; i <= arr.length - 11; i++) {
          if (arr[i] === 1 && arr[i+1] === 0 && arr[i+2] === 1 && arr[i+3] === 1 && arr[i+4] === 1 &&
              arr[i+5] === 0 && arr[i+6] === 1 && arr[i+7] === 0 && arr[i+8] === 0 && arr[i+9] === 0 && arr[i+10] === 0) score += 40;
          if (arr[i] === 0 && arr[i+1] === 0 && arr[i+2] === 0 && arr[i+3] === 0 && arr[i+4] === 1 &&
              arr[i+5] === 0 && arr[i+6] === 1 && arr[i+7] === 1 && arr[i+8] === 1 && arr[i+9] === 0 && arr[i+10] === 1) score += 40;
        }
      };
      for (let r = 0; r < size; r++) matchFinderPat(g[r]);
      for (let c = 0; c < size; c++) {
        const colArr = new Int8Array(size);
        for (let r = 0; r < size; r++) colArr[r] = g[r][c];
        matchFinderPat(colArr);
      }

      let dark = 0;
      for (let r = 0; r < size; r++) for (let c = 0; c < size; c++) if (g[r][c]) dark++;
      const pct = Math.abs(Math.floor((dark * 100) / (size * size)) - 50);
      score += Math.floor(pct / 5) * 10;
      return score;
    }

    let best = null, bestScore = Infinity;
    for (let m = 0; m < 8; m++) {
      const candidate = applyMask(mod, m);
      const s = penalty(candidate);
      if (s < bestScore) {
        bestScore = s;
        best = candidate;
      }
    }
    return best;
  }

  global.renderQRCodeCanvas = function renderQRCodeCanvas(canvas, text, sizePx) {
    const bytes = new TextEncoder().encode(text);
    const { ver, bits } = encodeData(bytes);
    const matrix = buildMatrix(ver, bits);
    const modules = matrix.length;
    const quiet = 2;
    const total = modules + quiet * 2;
    const scale = Math.max(4, Math.floor((sizePx || 200) / total));
    const dim = total * scale;

    canvas.width = dim;
    canvas.height = dim;
    const ctx = canvas.getContext('2d');
    ctx.fillStyle = '#ffffff';
    ctx.fillRect(0, 0, dim, dim);
    ctx.fillStyle = '#0f172a';
    for (let r = 0; r < modules; r++) {
      for (let c = 0; c < modules; c++) {
        if (matrix[r][c]) {
          ctx.fillRect((c + quiet) * scale, (r + quiet) * scale, scale, scale);
        }
      }
    }
  };
})(window);

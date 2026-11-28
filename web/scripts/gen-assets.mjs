// Generates the UI's pixel art: web/assets/atlas.png and atlas.json (a
// PixiJS spritesheet). Everything is drawn here, in code, for this project
// and released under CC0 (web/assets/LICENSE). Run: npm run assets.
import { writeFileSync, mkdirSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { encodePNG } from './png.mjs';

const OUT = join(dirname(fileURLToPath(import.meta.url)), '..', 'assets');
const CELL = 16;
const COLS = 16;

/** Frame is one sprite being drawn. */
class Frame {
  constructor(w = CELL, h = CELL) {
    this.w = w;
    this.h = h;
    this.px = new Array(w * h).fill(null);
  }
  set(x, y, c) {
    if (x >= 0 && y >= 0 && x < this.w && y < this.h) this.px[y * this.w + x] = c;
  }
  get(x, y) {
    return x >= 0 && y >= 0 && x < this.w && y < this.h ? this.px[y * this.w + x] : null;
  }
  rect(x, y, w, h, c) {
    for (let j = 0; j < h; j++) for (let i = 0; i < w; i++) this.set(x + i, y + j, c);
  }
  /** rows draws a pattern: one string per row, '.' is transparent. */
  rows(x, y, lines, pal) {
    lines.forEach((line, j) => [...line].forEach((ch, i) => ch !== '.' && this.set(x + i, y + j, pal[ch])));
  }
  mirror() {
    const f = new Frame(this.w, this.h);
    for (let y = 0; y < this.h; y++) for (let x = 0; x < this.w; x++) f.set(this.w - 1 - x, y, this.get(x, y));
    return f;
  }
}

const frames = [];
function add(name, f) {
  frames.push({ name, f });
}

// ---- Palette ----
const C = {
  out: '#1d1f27', hair: '#4a3222', skin: '#f1c27d', skinS: '#d9a066', eye: '#1d1f27',
  shirt: '#ffffff', shirtS: '#c9c9c9', pants: '#384766', shoe: '#2a2a30',
  wood: '#c8a26b', woodL: '#b48d58', carpet: '#59677e', carpetD: '#526077',
  wallTop: '#30343f', wall: '#6b7385', wallD: '#4a5060', door: '#8b5a2b', doorD: '#6e4521',
  desk: '#8d6748', deskD: '#6c4e36', mon: '#262a33', screen: '#1a1d24', glow: '#7fd6ff', glowD: '#3fa9d8',
  cork: '#b88a55', corkD: '#a37744', frame: '#6e4a2a', table: '#d9b27c', tableD: '#b8915d',
  rack: '#2b2f36', rackD: '#1c1f24', rackL: '#454b55', bank: '#12241a', gold: '#c9a227',
  white: '#f4f4f4', paper: '#fffbe6', line: '#9aa3b5', red: '#d94b4b', redD: '#a33232', green: '#3fae5a',
  greenD: '#2b7d40', yellow: '#f0c43c', yellowD: '#c99a1d', gray: '#8a8f99', grayD: '#5c616b', blue: '#9fd3ff',
  brown: '#7a4f2a', brownL: '#a06a3a', box: '#c49a6c', boxD: '#9c7449', leaf: '#4f9a4a', leafD: '#367a35', pot: '#a2593b',
  rug: '#9c3d3d', rugL: '#c25b5b', steel: '#b9bec7', coffee: '#4b2e1e',
};

// ---- Agents: a tinted shirt layer over an untinted base layer ----
function head(f, dir, dy) {
  const y = 1 + dy;
  if (dir === 'up') {
    f.rect(5, y, 6, 5, C.hair);
    f.rect(6, y + 5, 4, 1, C.skinS);
    return;
  }
  f.rect(5, y, 6, 2, C.hair);
  if (dir === 'down') {
    f.set(5, y + 2, C.hair); f.set(10, y + 2, C.hair);
    f.rect(6, y + 2, 4, 1, C.skin);
    f.rect(5, y + 3, 6, 2, C.skin);
    f.set(6, y + 3, C.eye); f.set(9, y + 3, C.eye);
    f.rect(6, y + 5, 4, 1, C.skinS);
  } else { // left (right is mirrored)
    f.rect(7, y + 2, 4, 1, C.hair);
    f.rect(5, y + 2, 2, 1, C.skin);
    f.rect(5, y + 3, 5, 2, C.skin);
    f.set(10, y + 3, C.hair); f.set(10, y + 4, C.hair);
    f.set(6, y + 3, C.eye);
    f.rect(6, y + 5, 3, 1, C.skinS);
  }
}

function torso(base, shirt, dir, pose, fr, dy) {
  const y = 7 + dy;
  if (dir === 'left') {
    shirt.rect(5, y, 6, 5, C.shirt);
    shirt.rect(7, y + 1, 2, 3, C.shirtS);
    base.set(7, y + 4, C.skin);
    return;
  }
  shirt.rect(4, y, 8, 5, C.shirt);
  shirt.rect(3, y + 1, 1, 3, C.shirtS);
  shirt.rect(12, y + 1, 1, 3, C.shirtS);
  if (pose === 'type') { // hands forward on the keyboard, alternating
    base.set(fr ? 4 : 5, y - 1, C.skin);
    base.set(fr ? 10 : 11, y - 1, C.skin);
  } else if (pose === 'carry') {
    base.set(5, y + 2, C.skin); base.set(10, y + 2, C.skin);
  } else {
    base.set(3, y + 4, C.skin); base.set(12, y + 4, C.skin);
  }
}

function legs(f, dir, pose, fr) {
  const walking = pose === 'walk';
  if (dir === 'left') {
    if (walking && fr === 0) {
      f.rect(5, 12, 2, 3, C.pants); f.rect(9, 12, 2, 3, C.pants);
      f.rect(4, 15, 3, 1, C.shoe); f.rect(9, 15, 3, 1, C.shoe);
    } else {
      f.rect(6, 12, 4, 3, C.pants);
      f.rect(5, 15, 5, 1, C.shoe);
    }
    return;
  }
  const lift = walking ? (fr === 0 ? [0, 1] : [1, 0]) : [0, 0];
  f.rect(5, 12, 2, 3 - lift[0], C.pants); f.rect(5, 15 - lift[0], 2, 1, C.shoe);
  f.rect(9, 12, 2, 3 - lift[1], C.pants); f.rect(9, 15 - lift[1], 2, 1, C.shoe);
}

/** outline adds a dark outline around the union of the two layers. */
function outline(base, shirt) {
  const solid = (x, y) => base.get(x, y) !== null || shirt.get(x, y) !== null;
  const add = [];
  for (let y = 0; y < CELL; y++) for (let x = 0; x < CELL; x++) {
    if (solid(x, y)) continue;
    if (solid(x - 1, y) || solid(x + 1, y) || solid(x, y - 1) || solid(x, y + 1)) add.push([x, y]);
  }
  for (const [x, y] of add) base.set(x, y, C.out);
}

function agent(dir, pose, fr) {
  const d = dir === 'right' ? 'left' : dir;
  const base = new Frame(), shirt = new Frame();
  const dy = pose === 'idle' && fr === 1 ? 1 : 0;
  legs(base, d, pose, fr);
  head(base, d, dy);
  torso(base, shirt, d, pose, fr, dy);
  outline(base, shirt);
  const suffix = `${dir}_${pose}_${fr}`;
  add(`agent_base_${suffix}`, dir === 'right' ? base.mirror() : base);
  add(`agent_shirt_${suffix}`, dir === 'right' ? shirt.mirror() : shirt);
}

for (const dir of ['down', 'up', 'left', 'right']) for (const fr of [0, 1]) agent(dir, 'walk', fr);
for (const fr of [0, 1]) {
  agent('down', 'idle', fr);
  agent('up', 'type', fr);
  agent('down', 'carry', fr);
}

// ---- Accessories (untinted overlays on the agent cell) ----
{
  const g = new Frame();
  g.rows(5, 4, ['kbkkbk'], { k: C.out, b: C.blue });
  add('acc_glasses_down', g);
  const gl = new Frame();
  gl.rows(5, 4, ['kbk'], { k: C.out, b: C.blue });
  add('acc_glasses_left', gl);
  add('acc_glasses_right', gl.mirror());
  const cb = new Frame();
  cb.rows(0, 8, ['.kk.', 'bppb', 'bplb', 'bppb', 'bplb', 'bbbb'], { k: C.grayD, b: C.brown, p: C.paper, l: C.line });
  add('acc_clipboard', cb);
  const mg = new Frame();
  mg.rows(12, 6, ['.ss.', 'sbbs', 'sbbs', '.ss.', '..h.', '...h'], { s: C.steel, b: C.blue, h: C.brown });
  add('acc_magnifier', mg);
  const bc = new Frame();
  bc.rows(11, 11, ['.hh.', 'bbbb', 'bgbb', 'bbbb'], { h: C.out, b: C.brown, g: C.gold });
  add('acc_briefcase', bc);
  const bx = new Frame();
  bx.rows(3, 7, ['dddddddddd', 'bbbbttbbbb', 'bbbbttbbbb', 'bbbbttbbbb', 'bbbbbbbbbb', 'dddddddddd'],
    { b: C.box, d: C.boxD, t: C.yellowD });
  add('acc_box', bx);
  const cd = new Frame();
  cd.rows(11, 7, ['kkkk', 'kppk', 'klpk', 'kppk', 'kkkk'], { k: C.out, p: C.paper, l: C.red });
  add('acc_card', cd);
}

// ---- Icons (10×10, drawn inside a cell) ----
const ICON = 10;
function icon(name, lines, pal) {
  const f = new Frame(ICON, ICON);
  f.rows(0, 0, lines, pal);
  add(`icon_${name}`, f);
}
icon('doc', ['.kkkkkk...', '.kwwwwkk..', '.kwlllwkk.', '.kwwwwwwk.', '.kwllllwk.', '.kwwwwwwk.', '.kwllllwk.', '.kwwwwwwk.', '.kkkkkkkk.', '..........'],
  { k: C.out, w: C.white, l: C.line });
icon('pencil', ['.......kk.', '......kpk.', '.....kyyk.', '....kyyk..', '...kyyk...', '..kyyk....', '.kwyk.....', '.kwk......', '.kk.......', '..........'],
  { k: C.out, y: C.yellow, p: C.red, w: C.paper });
icon('gear', ['...kk.....', '.k.gg.k...', '.kggggk...', 'kgg..ggk..', 'kg....gk..', 'kgg..ggk..', '.kggggk...', '.k.gg.k...', '...kk.....', '..........'],
  { k: C.out, g: C.gray });
icon('dots', ['..........', '..........', '..........', '..........', '.kk.kk.kk.', '.kk.kk.kk.', '..........', '..........', '..........', '..........'],
  { k: C.out });
icon('list', ['..........', '.g.kkkkkk.', '..........', '.g.kkkkkk.', '..........', '.g.kkkkkk.', '..........', '.g.kkkk...', '..........', '..........'],
  { k: C.out, g: C.green });
icon('coin', ['..kkkkk...', '.kyyyyyk..', 'kyyddyyyk.', 'kyydyyyyk.', 'kyyddyyyk.', 'kyyyydyyk.', 'kyyddyyyk.', '.kyyyyyk..', '..kkkkk...', '..........'],
  { k: C.yellowD, y: C.yellow, d: C.yellowD });
icon('bug', ['.k.....k..', '..k...k...', '...kkk....', 'k.krrrk.k.', '.krkrkrk..', 'kkrrkrrkk.', '.krkrkrk..', 'k.krrrk.k.', '...kkk....', '..........'],
  { k: C.out, r: C.red });
icon('check', ['..........', '........gg', '.......gg.', '......gg..', 'gg...gg...', '.gg.gg....', '..ggg.....', '...g......', '..........', '..........'],
  { g: C.green });
icon('cross', ['..........', '.rr....rr.', '..rr..rr..', '...rrrr...', '....rr....', '...rrrr...', '..rr..rr..', '.rr....rr.', '..........', '..........'],
  { r: C.red });
icon('bang', ['....rr....', '....rr....', '....rr....', '....rr....', '....rr....', '....rr....', '..........', '....rr....', '....rr....', '..........'],
  { r: C.red });
icon('vs', ['rrrrrrrrrr', 'rwrwrwwwwr', 'rwrwrwrrrr', 'rwrwrwwwwr', 'rrwrrrrrwr', 'rrwrrwwwwr', 'rrrrrrrrrr', '..........', '..........', '..........'],
  { r: C.red, w: C.white });
icon('handshake', ['..........', '..........', 'kk......kk', 'kssk..kssk', '.kssskssk.', '..ksssssk.', '...ksssk..', '....kkk...', '..........', '..........'],
  { k: C.out, s: C.skin });
icon('briefcase', ['..........', '...kkkk...', '...k..k...', '.kkkkkkkk.', '.kbbbbbbk.', '.kbbggbbk.', '.kbbbbbbk.', '.kkkkkkkk.', '..........', '..........'],
  { k: C.out, b: C.brown, g: C.gold });
icon('shrug', ['..........', 'k........k', '.k......k.', '..k....k..', '...kkkk...', '..........', '..........', '..........', '..........', '..........'],
  { k: C.out });

// ---- Speech bubble (14×13: body plus a tail) ----
{
  const b = new Frame(14, 13);
  b.rows(0, 0, ['..kkkkkkkkkk..', '.kwwwwwwwwwwk.', 'kwwwwwwwwwwwwk', 'kwwwwwwwwwwwwk', 'kwwwwwwwwwwwwk', 'kwwwwwwwwwwwwk',
    'kwwwwwwwwwwwwk', 'kwwwwwwwwwwwwk', 'kwwwwwwwwwwwwk', '.kwwwwwwwwwwk.', '..kkkwwkkkkk..', '....kwk.......', '.....k........'],
  { k: C.out, w: C.white });
  add('bubble', b);
}

// ---- Effects ----
{
  const coin = new Frame(5, 5);
  coin.rows(0, 0, ['.ddd.', 'dyyyd', 'dyydd', 'dyyyd', '.ddd.'], { d: C.yellowD, y: C.yellow });
  add('fx_coin', coin);
  for (const fr of [0, 1]) {
    const bug = new Frame(7, 6);
    bug.rows(0, 0, fr ? ['k.....k', '.krrrk.', 'krkrkrk', '.krrrk.', 'k.....k', '.......'] : ['.k...k.', 'kkrrrkk', '.rkrkr.', 'kkrrrkk', '.k...k.', '.......'],
      { k: C.out, r: C.red });
    add(`fx_bug_${fr}`, bug);
  }
  for (const fr of [0, 1]) {
    const al = new Frame(8, 8);
    al.rows(0, 0, ['..kkkk..', '.krrrrk.', 'krRRRRrk', 'krRRRRrk', 'krrrrrrk', 'kkkkkkkk', '.kggggk.', '........'],
      { k: C.out, r: fr ? C.redD : C.red, R: fr ? C.red : '#ff8a8a', g: C.grayD });
    add(`fx_alarm_${fr}`, al);
  }
  const conf = [C.red, C.yellow, C.green, C.blue, C.rugL];
  for (const fr of [0, 1, 2]) {
    const f = new Frame();
    for (let i = 0; i < 14; i++) {
      const a = (i / 14) * Math.PI * 2, r = 3 + fr * 2.5;
      f.set(Math.round(8 + Math.cos(a) * r), Math.round(8 + Math.sin(a) * r * 0.8), conf[i % conf.length]);
    }
    add(`fx_confetti_${fr}`, f);
  }
  const card = new Frame(6, 7);
  card.rows(0, 0, ['.kk...', 'kppppk', 'kpllpk', 'kppppk', 'kpllpk', 'kppppk', 'kkkkkk'], { k: C.out, p: C.paper, l: C.line });
  add('fx_card', card);
  const sub = new Frame(4, 5);
  sub.rows(0, 0, ['kkkk', 'kbbk', 'kbbk', 'kbbk', 'kkkk'], { k: C.out, b: C.blue });
  add('fx_subcard', sub);
}

// ---- Tiles ----
function tile(name, draw) {
  const f = new Frame();
  draw(f);
  add(`tile_${name}`, f);
}
tile('floor', (f) => {
  f.rect(0, 0, 16, 16, C.wood);
  for (const y of [3, 7, 11, 15]) f.rect(0, y, 16, 1, C.woodL);
  for (const [x, y] of [[5, 0], [12, 4], [2, 8], [9, 12]]) f.rect(x, y, 1, 3, C.woodL);
});
tile('carpet', (f) => {
  f.rect(0, 0, 16, 16, C.carpet);
  for (let y = 1; y < 16; y += 4) for (let x = (y >> 2) % 2 ? 3 : 1; x < 16; x += 4) f.set(x, y, C.carpetD);
});
tile('wall_top', (f) => f.rect(0, 0, 16, 16, C.wallTop));
tile('wall', (f) => {
  f.rect(0, 0, 16, 16, C.wall);
  f.rect(0, 13, 16, 3, C.wallD);
  f.rect(0, 0, 16, 1, C.wallTop);
});
tile('door', (f) => {
  f.rect(0, 0, 16, 16, C.wallTop);
  f.rect(2, 0, 12, 16, C.door);
  f.rect(3, 1, 10, 6, C.doorD);
  f.rect(3, 9, 10, 6, C.doorD);
  f.rect(11, 8, 2, 2, C.gold);
});
tile('desk', (f) => {
  f.rect(1, 5, 14, 9, C.desk);
  f.rect(1, 13, 14, 1, C.deskD);
  f.rect(1, 14, 2, 2, C.deskD); f.rect(13, 14, 2, 2, C.deskD);
  f.rect(4, 0, 8, 7, C.mon);
  f.rect(5, 1, 6, 5, C.screen);
  f.rect(7, 7, 2, 1, C.mon);
  f.rect(5, 9, 6, 2, C.grayD); // keyboard
});
tile('monitor_on', (f) => {
  f.rect(5, 1, 6, 5, C.glow);
  f.rect(6, 2, 3, 1, C.glowD); f.rect(6, 4, 4, 1, C.glowD);
});
tile('board', (f) => {
  f.rect(0, 0, 16, 16, C.wall);
  f.rect(0, 1, 16, 13, C.frame);
  f.rect(0, 2, 16, 11, C.cork);
  for (const [x, y] of [[3, 4], [10, 9], [6, 11], [13, 3]]) f.set(x, y, C.corkD);
});
tile('table', (f) => {
  f.rect(0, 0, 16, 16, C.table);
  f.rect(0, 15, 16, 1, C.tableD);
  f.rect(0, 0, 16, 1, C.tableD);
});
tile('rack', (f) => {
  f.rect(1, 0, 14, 16, C.rack);
  for (let y = 1; y < 16; y += 3) f.rect(2, y, 12, 2, C.rackL);
  f.rect(1, 15, 14, 1, C.rackD);
});
tile('bank', (f) => {
  f.rect(0, 0, 16, 16, C.wall);
  f.rect(0, 1, 16, 14, C.gold);
  f.rect(0, 2, 16, 12, C.bank);
});
tile('counter', (f) => {
  f.rect(0, 2, 16, 14, C.steel);
  f.rect(0, 2, 16, 2, C.white);
  f.rect(0, 15, 16, 1, C.grayD);
});
tile('coffee', (f) => {
  f.rect(0, 2, 16, 14, C.steel);
  f.rect(0, 2, 16, 2, C.white);
  f.rect(3, 0, 10, 11, C.grayD);
  f.rect(5, 2, 6, 3, C.out);
  f.rect(6, 7, 4, 4, C.white);
  f.rect(7, 8, 2, 2, C.coffee);
});
tile('plant', (f) => {
  f.rect(0, 0, 16, 16, C.wood);
  f.rows(2, 1, ['...ll.ll...', '..lLlLLll..', '.lLLlLlLLl.', '..lLLLLLl..', '...lLlLl...', '....lll....'], { l: C.leaf, L: C.leafD });
  f.rect(5, 8, 6, 6, C.pot);
  f.rect(4, 8, 8, 1, C.redD);
});
tile('rug', (f) => {
  f.rect(0, 0, 16, 16, C.rug);
  f.rect(1, 1, 14, 14, C.rugL);
  f.rect(2, 2, 12, 12, C.rug);
});

// ---- Pack ----
const rows = Math.ceil(frames.length / COLS);
const W = COLS * CELL, H = rows * CELL;
const buf = Buffer.alloc(W * H * 4);
const json = { frames: {}, meta: { app: 'gauntlet gen-assets', image: 'atlas.png', format: 'RGBA8888', size: { w: W, h: H }, scale: 1 } };
frames.forEach(({ name, f }, i) => {
  const ox = (i % COLS) * CELL, oy = Math.floor(i / COLS) * CELL;
  for (let y = 0; y < f.h; y++) for (let x = 0; x < f.w; x++) {
    const c = f.get(x, y);
    if (!c) continue;
    const o = ((oy + y) * W + ox + x) * 4;
    buf[o] = parseInt(c.slice(1, 3), 16);
    buf[o + 1] = parseInt(c.slice(3, 5), 16);
    buf[o + 2] = parseInt(c.slice(5, 7), 16);
    buf[o + 3] = 255;
  }
  json.frames[name] = { frame: { x: ox, y: oy, w: f.w, h: f.h }, sourceSize: { w: f.w, h: f.h },
    spriteSourceSize: { x: 0, y: 0, w: f.w, h: f.h } };
});
mkdirSync(OUT, { recursive: true });
writeFileSync(join(OUT, 'atlas.png'), encodePNG(W, H, buf));
writeFileSync(join(OUT, 'atlas.json'), JSON.stringify(json, null, 1) + '\n');
console.log(`wrote ${frames.length} frames (${W}×${H}) to ${OUT}`);

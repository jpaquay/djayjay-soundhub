const SVG_NS = 'http://www.w3.org/2000/svg';

const ICON_SHAPES = {
  play: [
    ['polygon', { points: '6 4 20 12 6 20 6 4' }],
  ],
  pause: [
    ['rect', { x: '6', y: '4', width: '4', height: '16' }],
    ['rect', { x: '14', y: '4', width: '4', height: '16' }],
  ],
  stop: [
    ['rect', { x: '6', y: '6', width: '12', height: '12', rx: '1' }],
  ],
  cue: [
    ['circle', { cx: '12', cy: '12', r: '9' }],
    ['path', { d: 'M14.5 9.5a3.5 3.5 0 1 0 0 5' }],
  ],
  sync: [
    ['path', { d: 'M4 12a8 8 0 0 1 13.7-5.7' }],
    ['polyline', { points: '18 3 18 7 14 7' }],
    ['path', { d: 'M20 12a8 8 0 0 1-13.7 5.7' }],
    ['polyline', { points: '6 21 6 17 10 17' }],
  ],
  loop: [
    ['polyline', { points: '17 2 21 6 17 10' }],
    ['path', { d: 'M3 11v-1a4 4 0 0 1 4-4h14' }],
    ['polyline', { points: '7 22 3 18 7 14' }],
    ['path', { d: 'M21 13v1a4 4 0 0 1-4 4H3' }],
  ],
  lock: [
    ['rect', { x: '5', y: '11', width: '14', height: '10', rx: '2' }],
    ['path', { d: 'M8 11V7a4 4 0 0 1 8 0v4' }],
  ],
  unlock: [
    ['rect', { x: '5', y: '11', width: '14', height: '10', rx: '2' }],
    ['path', { d: 'M8 11V7a4 4 0 0 1 7.7-1.5' }],
  ],
  volume: [
    ['polygon', { points: '11 5 6 9 2 9 2 15 6 15 11 19 11 5' }],
    ['path', { d: 'M15.5 8.5a5 5 0 0 1 0 7' }],
    ['path', { d: 'M18.5 5.5a9 9 0 0 1 0 13' }],
  ],
  mute: [
    ['polygon', { points: '11 5 6 9 2 9 2 15 6 15 11 19 11 5' }],
    ['line', { x1: '22', y1: '9', x2: '16', y2: '15' }],
    ['line', { x1: '16', y1: '9', x2: '22', y2: '15' }],
  ],
  speaker: [
    ['rect', { x: '5', y: '3', width: '14', height: '18', rx: '2' }],
    ['circle', { cx: '12', cy: '14', r: '4' }],
    ['circle', { cx: '12', cy: '7', r: '1' }],
  ],
  cast: [
    ['path', { d: 'M2 16.1A5 5 0 0 1 5.9 20' }],
    ['path', { d: 'M2 12.05A9 9 0 0 1 9.95 20' }],
    ['path', { d: 'M2 8V6a2 2 0 0 1 2-2h16a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2h-6' }],
    ['line', { x1: '2', y1: '20', x2: '2.01', y2: '20' }],
  ],
  sonos: [
    ['rect', { x: '3', y: '6', width: '18', height: '12', rx: '3' }],
    ['circle', { cx: '8.5', cy: '12', r: '2' }],
    ['circle', { cx: '15.5', cy: '12', r: '2' }],
  ],
  search: [
    ['circle', { cx: '11', cy: '11', r: '7' }],
    ['line', { x1: '20', y1: '20', x2: '16.2', y2: '16.2' }],
  ],
  plus: [
    ['line', { x1: '12', y1: '5', x2: '12', y2: '19' }],
    ['line', { x1: '5', y1: '12', x2: '19', y2: '12' }],
  ],
  close: [
    ['line', { x1: '18', y1: '6', x2: '6', y2: '18' }],
    ['line', { x1: '6', y1: '6', x2: '18', y2: '18' }],
  ],
  refresh: [
    ['polyline', { points: '23 4 23 10 17 10' }],
    ['path', { d: 'M20.49 15a9 9 0 1 1-2.12-9.36L23 10' }],
  ],
  download: [
    ['path', { d: 'M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4' }],
    ['polyline', { points: '7 10 12 15 17 10' }],
    ['line', { x1: '12', y1: '15', x2: '12', y2: '3' }],
  ],
  upload: [
    ['path', { d: 'M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4' }],
    ['polyline', { points: '17 8 12 3 7 8' }],
    ['line', { x1: '12', y1: '3', x2: '12', y2: '15' }],
  ],
  folder: [
    ['path', { d: 'M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7Z' }],
  ],
  cloud: [
    ['path', { d: 'M17.5 19H7a4.5 4.5 0 0 1-.5-8.97A6 6 0 0 1 18.2 8.8 4 4 0 0 1 17.5 19Z' }],
  ],
  disc: [
    ['circle', { cx: '12', cy: '12', r: '9' }],
    ['circle', { cx: '12', cy: '12', r: '2.5' }],
  ],
  sliders: [
    ['line', { x1: '4', y1: '21', x2: '4', y2: '14' }],
    ['line', { x1: '4', y1: '10', x2: '4', y2: '3' }],
    ['line', { x1: '12', y1: '21', x2: '12', y2: '12' }],
    ['line', { x1: '12', y1: '8', x2: '12', y2: '3' }],
    ['line', { x1: '20', y1: '21', x2: '20', y2: '16' }],
    ['line', { x1: '20', y1: '12', x2: '20', y2: '3' }],
    ['line', { x1: '1', y1: '14', x2: '7', y2: '14' }],
    ['line', { x1: '9', y1: '8', x2: '15', y2: '8' }],
    ['line', { x1: '17', y1: '16', x2: '23', y2: '16' }],
  ],
  sparkles: [
    ['path', { d: 'M12 3l1.8 4.2L18 9l-4.2 1.8L12 15l-1.8-4.2L6 9l4.2-1.8L12 3Z' }],
    ['path', { d: 'M19 15l.9 2.1L22 18l-2.1.9L19 21l-.9-2.1L16 18l2.1-.9L19 15Z' }],
  ],
  alert: [
    ['path', { d: 'M10.3 3.9 1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0Z' }],
    ['line', { x1: '12', y1: '9', x2: '12', y2: '13' }],
    ['line', { x1: '12', y1: '17', x2: '12.01', y2: '17' }],
  ],
  check: [
    ['polyline', { points: '20 6 9 17 4 12' }],
  ],
  panic: [
    ['circle', { cx: '12', cy: '12', r: '9' }],
    ['line', { x1: '5.6', y1: '5.6', x2: '18.4', y2: '18.4' }],
  ],
  midi: [
    ['rect', { x: '3', y: '5', width: '18', height: '14', rx: '2' }],
    ['line', { x1: '8', y1: '5', x2: '8', y2: '13' }],
    ['line', { x1: '12', y1: '5', x2: '12', y2: '13' }],
    ['line', { x1: '16', y1: '5', x2: '16', y2: '13' }],
  ],
  queue: [
    ['line', { x1: '4', y1: '6', x2: '20', y2: '6' }],
    ['line', { x1: '4', y1: '12', x2: '16', y2: '12' }],
    ['line', { x1: '4', y1: '18', x2: '12', y2: '18' }],
    ['polyline', { points: '16 15 20 18 16 21' }],
  ],
  menu: [
    ['line', { x1: '4', y1: '6', x2: '20', y2: '6' }],
    ['line', { x1: '4', y1: '12', x2: '20', y2: '12' }],
    ['line', { x1: '4', y1: '18', x2: '20', y2: '18' }],
  ],
  chevronDown: [
    ['polyline', { points: '6 9 12 15 18 9' }],
  ],
  sun: [
    ['circle', { cx: '12', cy: '12', r: '4' }],
    ['line', { x1: '12', y1: '2', x2: '12', y2: '4' }],
    ['line', { x1: '12', y1: '20', x2: '12', y2: '22' }],
    ['line', { x1: '4.93', y1: '4.93', x2: '6.34', y2: '6.34' }],
    ['line', { x1: '17.66', y1: '17.66', x2: '19.07', y2: '19.07' }],
    ['line', { x1: '2', y1: '12', x2: '4', y2: '12' }],
    ['line', { x1: '20', y1: '12', x2: '22', y2: '12' }],
    ['line', { x1: '4.93', y1: '19.07', x2: '6.34', y2: '17.66' }],
    ['line', { x1: '17.66', y1: '6.34', x2: '19.07', y2: '4.93' }],
  ],
  moon: [
    ['path', { d: 'M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79Z' }],
  ],
  eye: [
    ['path', { d: 'M2 12s3.6-7 10-7 10 7 10 7-3.6 7-10 7-10-7-10-7Z' }],
    ['circle', { cx: '12', cy: '12', r: '3' }],
  ],
  user: [
    ['path', { d: 'M20 21v-2a4 4 0 0 0-4-4H8a4 4 0 0 0-4 4v2' }],
    ['circle', { cx: '12', cy: '7', r: '4' }],
  ],
  logIn: [
    ['path', { d: 'M15 3h4a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2h-4' }],
    ['polyline', { points: '10 17 15 12 10 7' }],
    ['line', { x1: '15', y1: '12', x2: '3', y2: '12' }],
  ],
  logOut: [
    ['path', { d: 'M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4' }],
    ['polyline', { points: '16 17 21 12 16 7' }],
    ['line', { x1: '21', y1: '12', x2: '9', y2: '12' }],
  ],
  slip: [
    ['path', { d: 'M4 17l6-6-6-6' }],
    ['line', { x1: '12', y1: '19', x2: '20', y2: '19' }],
  ],
  quantize: [
    ['rect', { x: '3', y: '4', width: '18', height: '16', rx: '2' }],
    ['line', { x1: '9', y1: '4', x2: '9', y2: '20' }],
    ['line', { x1: '15', y1: '4', x2: '15', y2: '20' }],
  ],
  layers: [
    ['polygon', { points: '12 2 2 7 12 12 22 7 12 2' }],
    ['polyline', { points: '2 12 12 17 22 12' }],
    ['polyline', { points: '2 17 12 22 22 17' }],
  ],
  music: [
    ['path', { d: 'M9 18V5l12-2v13' }],
    ['circle', { cx: '6', cy: '18', r: '3' }],
    ['circle', { cx: '18', cy: '16', r: '3' }],
  ],
  headphones: [
    ['path', { d: 'M3 18v-6a9 9 0 0 1 18 0v6' }],
    ['path', { d: 'M21 19a2 2 0 0 1-2 2h-1a2 2 0 0 1-2-2v-3a2 2 0 0 1 2-2h3Z' }],
    ['path', { d: 'M3 19a2 2 0 0 0 2 2h1a2 2 0 0 0 2-2v-3a2 2 0 0 0-2-2H3Z' }],
  ],
  trash: [
    ['polyline', { points: '3 6 5 6 21 6' }],
    ['path', { d: 'M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6m3 0V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2' }],
  ],
  save: [
    ['path', { d: 'M19 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11l5 5v11a2 2 0 0 1-2 2Z' }],
    ['polyline', { points: '17 21 17 13 7 13 7 21' }],
    ['polyline', { points: '7 3 7 8 15 8' }],
  ],
  github: [
    ['path', { d: 'M15 22v-4a4.8 4.8 0 0 0-1-3.5c3 0 6-2 6-5.5.08-1.25-.27-2.48-1-3.5.28-1.15.28-2.35 0-3.5 0 0-1 0-3 1.5-2.64-.5-5.36-.5-8 0C6 2 5 2 5 2c-.3 1.15-.3 2.35 0 3.5A5.403 5.403 0 0 0 4 9c0 3.5 3 5.5 6 5.5-.39.49-.68 1.05-.85 1.65-.17.6-.22 1.23-.15 1.85v4' }],
    ['path', { d: 'M9 18c-4.51 2-5-2-7-2' }],
  ],
  heart: [
    ['path', { d: 'M20.84 4.61a5.5 5.5 0 0 0-7.78 0L12 5.67l-1.06-1.06a5.5 5.5 0 0 0-7.78 7.78l1.06 1.06L12 21.23l7.78-7.78 1.06-1.06a5.5 5.5 0 0 0 0-7.78Z' }],
  ],
  shield: [
    ['path', { d: 'M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10Z' }],
  ],
  mic: [
    ['rect', { x: '9', y: '2', width: '6', height: '11', rx: '3' }],
    ['path', { d: 'M5 10v1a7 7 0 0 0 14 0v-1' }],
    ['line', { x1: '12', y1: '18', x2: '12', y2: '22' }],
    ['line', { x1: '8', y1: '22', x2: '16', y2: '22' }],
  ],
  grid: [
    ['rect', { x: '3', y: '3', width: '7', height: '7', rx: '1' }],
    ['rect', { x: '14', y: '3', width: '7', height: '7', rx: '1' }],
    ['rect', { x: '3', y: '14', width: '7', height: '7', rx: '1' }],
    ['rect', { x: '14', y: '14', width: '7', height: '7', rx: '1' }],
  ],
  help: [
    ['circle', { cx: '12', cy: '12', r: '9' }],
    ['path', { d: 'M9.1 9a3 3 0 0 1 5.8 1c0 2-3 2-3 4' }],
    ['line', { x1: '12', y1: '17', x2: '12.01', y2: '17' }],
  ],
  radio: [
    ['circle', { cx: '12', cy: '12', r: '2' }],
    ['path', { d: 'M16.24 7.76a6 6 0 0 1 0 8.48' }],
    ['path', { d: 'M7.76 16.24a6 6 0 0 1 0-8.48' }],
    ['path', { d: 'M19.07 4.93a10 10 0 0 1 0 14.14' }],
    ['path', { d: 'M4.93 19.07a10 10 0 0 1 0-14.14' }],
  ],
  server: [
    ['rect', { x: '3', y: '4', width: '18', height: '6', rx: '2' }],
    ['rect', { x: '3', y: '14', width: '18', height: '6', rx: '2' }],
    ['line', { x1: '7', y1: '7', x2: '7.01', y2: '7' }],
    ['line', { x1: '7', y1: '17', x2: '7.01', y2: '17' }],
  ],
  link: [
    ['path', { d: 'M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71' }],
    ['path', { d: 'M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71' }],
  ],
  arrowRight: [
    ['line', { x1: '5', y1: '12', x2: '19', y2: '12' }],
    ['polyline', { points: '12 5 19 12 12 19' }],
  ],
  arrowLeft: [
    ['line', { x1: '19', y1: '12', x2: '5', y2: '12' }],
    ['polyline', { points: '12 19 5 12 12 5' }],
  ],
  wand: [
    ['path', { d: 'M15 4V2' }],
    ['path', { d: 'M15 16v-2' }],
    ['path', { d: 'M8 9h2' }],
    ['path', { d: 'M20 9h2' }],
    ['path', { d: 'M17.8 11.8 19 13' }],
    ['path', { d: 'M15 9h0' }],
    ['path', { d: 'M17.8 6.2 19 5' }],
    ['path', { d: 'M3 21l9-9' }],
  ],
  video: [
    ['rect', { x: '2', y: '6', width: '14', height: '12', rx: '2' }],
    ['polygon', { points: '16 10 22 7 22 17 16 14 16 10' }],
  ],
};

/**
 * Create a monochrome stroke SVG icon element.
 * @param {string} name
 * @param {number} [size=16]
 * @returns {SVGSVGElement}
 */
export function icon(name, size = 16) {
  const svg = document.createElementNS(SVG_NS, 'svg');
  const px = String(Number.isFinite(size) && size > 0 ? size : 16);
  svg.setAttribute('width', px);
  svg.setAttribute('height', px);
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('fill', 'none');
  svg.setAttribute('stroke', 'currentColor');
  svg.setAttribute('stroke-width', '2');
  svg.setAttribute('stroke-linecap', 'round');
  svg.setAttribute('stroke-linejoin', 'round');
  svg.setAttribute('aria-hidden', 'true');
  svg.setAttribute('focusable', 'false');

  const shapes = ICON_SHAPES[name] || [['circle', { cx: '12', cy: '12', r: '4' }]];
  for (const [tag, attrs] of shapes) {
    const node = document.createElementNS(SVG_NS, tag);
    for (const [k, v] of Object.entries(attrs)) {
      node.setAttribute(k, v);
    }
    svg.appendChild(node);
  }
  return svg;
}

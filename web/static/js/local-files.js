import { normalizeKeyToCamelot } from './camelot.js';

/**
 * Browser-native Local Folder / File Picker + Drag-and-Drop Loader,
 * client-side ID3v2 / FLAC Vorbis / MP4 ilst / filename metadata sniffer,
 * and IndexedDB persistence for cues, BPM, key, peak strips, and directory handles.
 */

const AUDIO_EXTS = new Set(['mp3', 'flac', 'wav', 'aiff', 'aif', 'ogg', 'opus', 'm4a', 'aac', 'webm']);
const DRM_EXTS = new Set(['m4p', 'wma']);
const DB_NAME = 'djayjay-local-v1';
const DB_VERSION = 2;
const STORE_META = 'track_meta';
const STORE_DIRS = 'dir_handles';
const LAST_FOLDER_KEY = 'last_folder';

const objectUrlCache = new Map();

function fileExt(name) {
  const idx = String(name || '').lastIndexOf('.');
  return idx > 0 ? name.slice(idx + 1).toLowerCase() : '';
}

export function isSupportedAudioFile(file) {
  if (!file || file.size === 0) return false;
  const ext = fileExt(file?.name);
  return AUDIO_EXTS.has(ext) || DRM_EXTS.has(ext);
}

export function localFileKey(file) {
  return `${file.name}:${file.size}:${file.lastModified || 0}`;
}

function parseFilenameMetadata(name) {
  const stem = String(name || 'Untitled').replace(/\.[^.]+$/, '').replace(/^\d+[\s._-]+/, '');
  const parts = stem.split(/\s+-\s+/);
  if (parts.length >= 2) {
    return {
      artist: parts[0].trim() || 'Local Artist',
      title: parts.slice(1).join(' - ').trim() || stem,
    };
  }
  return { artist: 'Local File', title: stem || 'Untitled' };
}

function decodeTextFrame(bytes, encodingByte) {
  if (!bytes || !bytes.length) return '';
  try {
    if (encodingByte === 1 || encodingByte === 2) {
      const dec = new TextDecoder(encodingByte === 2 ? 'utf-16be' : 'utf-16le');
      return dec.decode(bytes).replace(/\0/g, '').trim();
    }
    if (encodingByte === 3) {
      return new TextDecoder('utf-8').decode(bytes).replace(/\0/g, '').trim();
    }
    return new TextDecoder('iso-8859-1').decode(bytes).replace(/\0/g, '').trim();
  } catch {
    return '';
  }
}

function parseID3v2Header(buf) {
  if (buf.length < 10) return null;
  if (buf[0] !== 0x49 || buf[1] !== 0x44 || buf[2] !== 0x33) return null;
  const ver = buf[3];
  const size =
    ((buf[6] & 0x7f) << 21) |
    ((buf[7] & 0x7f) << 14) |
    ((buf[8] & 0x7f) << 7) |
    (buf[9] & 0x7f);
  const limit = Math.min(buf.length, 10 + size);
  const out = {};

  let pos = 10;
  if (ver === 3 || ver === 4) {
    while (pos + 10 <= limit) {
      const frameId = String.fromCharCode(buf[pos], buf[pos + 1], buf[pos + 2], buf[pos + 3]);
      if (!/^[A-Z0-9]{4}$/.test(frameId)) break;
      const frameSize = ver === 4
        ? ((buf[pos + 4] & 0x7f) << 21) |
          ((buf[pos + 5] & 0x7f) << 14) |
          ((buf[pos + 6] & 0x7f) << 7) |
          (buf[pos + 7] & 0x7f)
        : ((buf[pos + 4] << 24) >>> 0) | (buf[pos + 5] << 16) | (buf[pos + 6] << 8) | buf[pos + 7];
      pos += 10;
      if (frameSize <= 0 || pos + frameSize > limit) break;
      const slice = buf.subarray(pos, pos + frameSize);
      if (frameId === 'TIT2') out.title = decodeTextFrame(slice.subarray(1), slice[0]);
      else if (frameId === 'TPE1') out.artist = decodeTextFrame(slice.subarray(1), slice[0]);
      else if (frameId === 'TALB') out.album = decodeTextFrame(slice.subarray(1), slice[0]);
      else if (frameId === 'TCON') out.genre = decodeTextFrame(slice.subarray(1), slice[0]);
      else if (frameId === 'TBPM') {
        const bpmNum = Number(decodeTextFrame(slice.subarray(1), slice[0]));
        if (Number.isFinite(bpmNum) && bpmNum >= 45 && bpmNum <= 240) out.bpm = bpmNum;
      } else if (frameId === 'TKEY') {
        out.rawKey = decodeTextFrame(slice.subarray(1), slice[0]);
      }
      pos += frameSize;
    }
  }
  return out;
}

function readUint32BE(buf, off) {
  return ((buf[off] << 24) >>> 0) | (buf[off + 1] << 16) | (buf[off + 2] << 8) | buf[off + 3];
}

function readUint32LE(buf, off) {
  return (buf[off] | (buf[off + 1] << 8) | (buf[off + 2] << 16) | ((buf[off + 3] << 24) >>> 0)) >>> 0;
}

function parseFlacVorbisComments(buf) {
  if (buf.length < 8) return null;
  if (buf[0] !== 0x66 || buf[1] !== 0x4c || buf[2] !== 0x61 || buf[3] !== 0x43) return null;
  const out = {};
  const dec = new TextDecoder('utf-8');
  let pos = 4;
  while (pos + 4 <= buf.length) {
    const hdr = buf[pos];
    const isLast = (hdr & 0x80) !== 0;
    const blockType = hdr & 0x7f;
    const len = (buf[pos + 1] << 16) | (buf[pos + 2] << 8) | buf[pos + 3];
    pos += 4;
    if (len < 0 || pos + len > buf.length) break;
    if (blockType === 4 && len >= 8) {
      let cPos = pos;
      const vendorLen = readUint32LE(buf, cPos);
      cPos += 4 + vendorLen;
      if (cPos + 4 <= pos + len) {
        const count = Math.min(256, readUint32LE(buf, cPos));
        cPos += 4;
        for (let i = 0; i < count && cPos + 4 <= pos + len; i += 1) {
          const itemLen = readUint32LE(buf, cPos);
          cPos += 4;
          if (itemLen === 0 || cPos + itemLen > pos + len) break;
          const entry = dec.decode(buf.subarray(cPos, cPos + itemLen));
          cPos += itemLen;
          const eq = entry.indexOf('=');
          if (eq <= 0) continue;
          const k = entry.slice(0, eq).trim().toUpperCase();
          const v = entry.slice(eq + 1).trim();
          if (!v) continue;
          if (k === 'TITLE') out.title = v;
          else if (k === 'ARTIST') out.artist = v;
          else if (k === 'ALBUM') out.album = v;
          else if (k === 'GENRE') out.genre = v;
          else if (k === 'BPM' || k === 'TEMPO') {
            const bpmNum = Number(v);
            if (Number.isFinite(bpmNum) && bpmNum >= 45 && bpmNum <= 240) out.bpm = bpmNum;
          } else if (k === 'INITIALKEY' || k === 'KEY') {
            out.rawKey = v;
          }
        }
      }
      break;
    }
    pos += len;
    if (isLast) break;
  }
  return out;
}

function scanMp4DrmAndTags(buf) {
  const ascii = new TextDecoder('latin1').decode(buf);
  if (ascii.includes('drms') || ascii.includes('sinf')) {
    return { drm: true };
  }
  const out = { drm: false };
  const utf8 = new TextDecoder('utf-8');
  const tagMap = [
    ['\u00a9nam', 'title'],
    ['\u00a9ART', 'artist'],
    ['\u00a9alb', 'album'],
    ['\u00a9gen', 'genre'],
  ];

  for (let i = 0; i + 24 <= buf.length; i += 1) {
    if (buf[i + 4] === 0x64 && buf[i + 5] === 0x61 && buf[i + 6] === 0x74 && buf[i + 7] === 0x61) {
      // Preceding atom header is 8 bytes before "data" container or right before it
      const parentOff = i - 8;
      if (parentOff < 0) continue;
      const parentSize = readUint32BE(buf, parentOff);
      const atomName = ascii.slice(parentOff + 4, parentOff + 8);
      const dataSize = readUint32BE(buf, i);
      if (dataSize < 16 || dataSize > 4096 || i + dataSize > buf.length || parentSize < dataSize) continue;
      const payload = buf.subarray(i + 16, i + dataSize);
      if (atomName === 'tmpo' && payload.length >= 2) {
        const bpm = (payload[0] << 8) | payload[1];
        if (bpm >= 45 && bpm <= 240) out.bpm = bpm;
      } else {
        for (const [fourcc, field] of tagMap) {
          if (atomName === fourcc && !out[field]) {
            const val = utf8.decode(payload).replace(/\0/g, '').trim();
            if (val) out[field] = val;
          }
        }
      }
    }
  }
  return out;
}

async function sniffFileHeader(file) {
  const fallback = parseFilenameMetadata(file.name);
  const ext = fileExt(file.name);
  const reason = ext === 'm4p' ? 'drm_m4p' : 'native';
  const meta = {
    title: fallback.title,
    artist: fallback.artist,
    album: '',
    genre: '',
    bpm: null,
    key_camelot: '',
    format: ext,
    playable_reason: reason,
  };

  try {
    const headBlob = file.slice(0, Math.min(file.size, 262144));
    const buf = new Uint8Array(await headBlob.arrayBuffer());
    if (ext === 'mp3') {
      const id3 = parseID3v2Header(buf);
      if (id3) {
        if (id3.title) meta.title = id3.title;
        if (id3.artist) meta.artist = id3.artist;
        if (id3.album) meta.album = id3.album;
        if (id3.genre) meta.genre = id3.genre;
        if (id3.bpm) meta.bpm = id3.bpm;
        if (id3.rawKey) meta.key_camelot = normalizeKeyToCamelot(id3.rawKey);
      }
    } else if (ext === 'flac') {
      const flac = parseFlacVorbisComments(buf);
      if (flac) {
        if (flac.title) meta.title = flac.title;
        if (flac.artist) meta.artist = flac.artist;
        if (flac.album) meta.album = flac.album;
        if (flac.genre) meta.genre = flac.genre;
        if (flac.bpm) meta.bpm = flac.bpm;
        if (flac.rawKey) meta.key_camelot = normalizeKeyToCamelot(flac.rawKey);
      }
    } else if (ext === 'm4a' || ext === 'm4p' || ext === 'aac' || ext === 'mp4') {
      const mp4 = scanMp4DrmAndTags(buf);
      if (mp4.drm) {
        meta.playable_reason = 'drm_m4p';
      } else {
        if (mp4.title) meta.title = mp4.title;
        if (mp4.artist) meta.artist = mp4.artist;
        if (mp4.album) meta.album = mp4.album;
        if (mp4.genre) meta.genre = mp4.genre;
        if (mp4.bpm) meta.bpm = mp4.bpm;
      }
    }
  } catch {
    // keep filename metadata fallback
  }

  return meta;
}

function openDb() {
  if (typeof indexedDB === 'undefined') return Promise.resolve(null);
  return new Promise((resolve) => {
    try {
      const req = indexedDB.open(DB_NAME, DB_VERSION);
      req.onupgradeneeded = () => {
        const db = req.result;
        if (!db.objectStoreNames.contains(STORE_META)) {
          db.createObjectStore(STORE_META, { keyPath: 'key' });
        }
        if (!db.objectStoreNames.contains(STORE_DIRS)) {
          db.createObjectStore(STORE_DIRS, { keyPath: 'key' });
        }
      };
      req.onsuccess = () => resolve(req.result);
      req.onerror = () => resolve(null);
    } catch {
      resolve(null);
    }
  });
}

export async function loadLocalTrackMeta(key) {
  const db = await openDb();
  if (!db) return null;
  return new Promise((resolve) => {
    try {
      const tx = db.transaction(STORE_META, 'readonly');
      const req = tx.objectStore(STORE_META).get(key);
      req.onsuccess = () => resolve(req.result || null);
      req.onerror = () => resolve(null);
    } catch {
      resolve(null);
    }
  });
}

export async function saveLocalTrackMeta(key, patch) {
  const db = await openDb();
  if (!db) return false;
  const existing = (await loadLocalTrackMeta(key)) || { key };
  const merged = { ...existing, ...(patch || {}), key, updatedAt: Date.now() };
  return new Promise((resolve) => {
    try {
      const tx = db.transaction(STORE_META, 'readwrite');
      const req = tx.objectStore(STORE_META).put(merged);
      req.onsuccess = () => resolve(true);
      req.onerror = () => resolve(false);
    } catch {
      resolve(false);
    }
  });
}

async function saveFolderHandle(dirHandle) {
  const db = await openDb();
  if (!db || !dirHandle) return false;
  return new Promise((resolve) => {
    try {
      const tx = db.transaction(STORE_DIRS, 'readwrite');
      const req = tx.objectStore(STORE_DIRS).put({
        key: LAST_FOLDER_KEY,
        name: dirHandle.name || 'Local Folder',
        handle: dirHandle,
        savedAt: Date.now(),
      });
      req.onsuccess = () => resolve(true);
      req.onerror = () => resolve(false);
    } catch {
      resolve(false);
    }
  });
}

export async function getSavedLocalFolder() {
  const db = await openDb();
  if (!db || !db.objectStoreNames.contains(STORE_DIRS)) return null;
  return new Promise((resolve) => {
    try {
      const tx = db.transaction(STORE_DIRS, 'readonly');
      const req = tx.objectStore(STORE_DIRS).get(LAST_FOLDER_KEY);
      req.onsuccess = () => {
        const item = req.result;
        if (!item?.handle) {
          resolve(null);
          return;
        }
        resolve({ name: item.name || item.handle.name || 'Local Folder', handle: item.handle, savedAt: item.savedAt });
      };
      req.onerror = () => resolve(null);
    } catch {
      resolve(null);
    }
  });
}

export async function forgetSavedLocalFolder() {
  const db = await openDb();
  if (!db || !db.objectStoreNames.contains(STORE_DIRS)) return false;
  return new Promise((resolve) => {
    try {
      const tx = db.transaction(STORE_DIRS, 'readwrite');
      const req = tx.objectStore(STORE_DIRS).delete(LAST_FOLDER_KEY);
      req.onsuccess = () => resolve(true);
      req.onerror = () => resolve(false);
    } catch {
      resolve(false);
    }
  });
}

export function getOrCreateObjectUrl(fileRecord) {
  const key = fileRecord?.localKey || fileRecord?.id;
  if (!key || !fileRecord?.file) return '';
  if (objectUrlCache.has(key)) return objectUrlCache.get(key);
  const url = URL.createObjectURL(fileRecord.file);
  objectUrlCache.set(key, url);
  return url;
}

export function revokeObjectUrl(key) {
  const url = objectUrlCache.get(key);
  if (url) {
    try {
      URL.revokeObjectURL(url);
    } catch {
      // ignore
    }
    objectUrlCache.delete(key);
  }
}

export function clearAllObjectUrls() {
  for (const url of objectUrlCache.values()) {
    try {
      URL.revokeObjectURL(url);
    } catch {
      // ignore
    }
  }
  objectUrlCache.clear();
}

export async function ingestLocalFiles(fileList) {
  const files = Array.from(fileList || []).filter(isSupportedAudioFile);
  const records = [];

  for (const file of files) {
    const key = localFileKey(file);
    const sniffed = await sniffFileHeader(file);
    const persisted = await loadLocalTrackMeta(key);

    records.push({
      id: `local:${key}`,
      localKey: key,
      source: 'local_file',
      file,
      title: sniffed.title,
      artist: sniffed.artist,
      album: sniffed.album,
      genre: sniffed.genre,
      format: sniffed.format,
      playable_reason: sniffed.playable_reason,
      file_size: file.size,
      bpm: persisted?.bpm ?? sniffed.bpm ?? null,
      beat_offset_ms: persisted?.beat_offset_ms ?? 0,
      key_camelot: persisted?.key_camelot ?? sniffed.key_camelot ?? '',
      lufs_integrated: persisted?.lufs_integrated ?? -14,
      replay_gain_db: persisted?.replay_gain_db ?? 0,
      mix_in_ms: persisted?.mix_in_ms ?? 0,
      mix_out_ms: persisted?.mix_out_ms ?? 0,
      duration_sec: persisted?.duration_sec ?? 0,
      cues: Array.isArray(persisted?.cues) ? persisted.cues : Array(8).fill(null),
      peaks: persisted?.peaks instanceof Uint8Array ? persisted.peaks : null,
      provenance: persisted?.bpm ? 'measured' : 'estimated',
    });
  }

  return records;
}

async function collectDirectoryFiles(dirHandle, out = [], depth = 0) {
  if (depth > 8) return out;
  for await (const entry of dirHandle.values()) {
    if (entry.kind === 'file') {
      const file = await entry.getFile();
      if (isSupportedAudioFile(file)) {
        out.push(file);
      }
    } else if (entry.kind === 'directory') {
      await collectDirectoryFiles(entry, out, depth + 1);
    }
  }
  return out;
}

export async function pickLocalFolder() {
  if (typeof window !== 'undefined' && typeof window.showDirectoryPicker === 'function') {
    const dirHandle = await window.showDirectoryPicker({ mode: 'read' });
    await saveFolderHandle(dirHandle);
    const files = await collectDirectoryFiles(dirHandle);
    const records = await ingestLocalFiles(files);
    return { folderName: dirHandle.name || 'Local Folder', records };
  }
  return null;
}

export async function reconnectSavedLocalFolder() {
  const saved = await getSavedLocalFolder();
  if (!saved?.handle) return null;
  const handle = saved.handle;
  if (typeof handle.queryPermission === 'function') {
    let perm = await handle.queryPermission({ mode: 'read' });
    if (perm !== 'granted' && typeof handle.requestPermission === 'function') {
      perm = await handle.requestPermission({ mode: 'read' });
    }
    if (perm !== 'granted') {
      throw new Error(`Read permission denied for ${saved.name}`);
    }
  }
  const files = await collectDirectoryFiles(handle);
  const records = await ingestLocalFiles(files);
  return { folderName: saved.name, records };
}

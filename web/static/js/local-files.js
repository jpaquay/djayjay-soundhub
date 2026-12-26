/**
 * Browser-native Local Folder / File Picker + Drag-and-Drop Loader,
 * client-side ID3v2 / MP4 / FLAC / filename metadata sniffer,
 * and IndexedDB persistence for cues, BPM, key, and peak strips.
 */

const AUDIO_EXTS = new Set(['mp3', 'flac', 'wav', 'aiff', 'aif', 'ogg', 'opus', 'm4a', 'aac', 'webm']);
const DRM_EXTS = new Set(['m4p', 'wma']);
const DB_NAME = 'djayjay-local-v1';
const STORE_NAME = 'track_meta';

const objectUrlCache = new Map();

function fileExt(name) {
  const idx = String(name || '').lastIndexOf('.');
  return idx > 0 ? name.slice(idx + 1).toLowerCase() : '';
}

export function isSupportedAudioFile(file) {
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

function scanMp4DrmOrTags(buf) {
  const ascii = new TextDecoder('latin1').decode(buf);
  if (ascii.includes('drms') || ascii.includes('sinf')) {
    return { drm: true };
  }
  return { drm: false };
}

async function sniffFileHeader(file) {
  const fallback = parseFilenameMetadata(file.name);
  const ext = fileExt(file.name);
  let reason = ext === 'm4p' ? 'drm_m4p' : 'native';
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
    const headBlob = file.slice(0, Math.min(file.size, 131072));
    const buf = new Uint8Array(await headBlob.arrayBuffer());
    if (ext === 'mp3') {
      const id3 = parseID3v2Header(buf);
      if (id3) {
        if (id3.title) meta.title = id3.title;
        if (id3.artist) meta.artist = id3.artist;
        if (id3.album) meta.album = id3.album;
        if (id3.genre) meta.genre = id3.genre;
        if (id3.bpm) meta.bpm = id3.bpm;
      }
    } else if (ext === 'm4a' || ext === 'm4p' || ext === 'aac') {
      const mp4 = scanMp4DrmOrTags(buf);
      if (mp4.drm) {
        meta.playable_reason = 'drm_m4p';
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
      const req = indexedDB.open(DB_NAME, 1);
      req.onupgradeneeded = () => {
        const db = req.result;
        if (!db.objectStoreNames.contains(STORE_NAME)) {
          db.createObjectStore(STORE_NAME, { keyPath: 'key' });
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
      const tx = db.transaction(STORE_NAME, 'readonly');
      const req = tx.objectStore(STORE_NAME).get(key);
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
      const tx = db.transaction(STORE_NAME, 'readwrite');
      const req = tx.objectStore(STORE_NAME).put(merged);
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
    const files = await collectDirectoryFiles(dirHandle);
    return ingestLocalFiles(files);
  }
  return null;
}

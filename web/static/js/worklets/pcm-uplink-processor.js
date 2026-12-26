/**
 * AudioWorkletProcessor: captures stereo Float32 inputs, batches 80ms of clamped
 * Int16 s16le interleaved PCM (<= 19.2 KiB @ 48 kHz), and transfers the ArrayBuffer
 * cleanly to the main thread. Supports { type: 'active', value: bool } toggle.
 */

class PcmUplinkProcessor extends AudioWorkletProcessor {
  constructor() {
    super();
    this.active = false;
    this.batchFrames = Math.min(4800, Math.max(128, Math.round(sampleRate * 0.08)));
    this.writeFrame = 0;
    this.buffer = new ArrayBuffer(this.batchFrames * 4);
    this.view = new DataView(this.buffer);

    this.port.onmessage = (event) => {
      const msg = event.data;
      if (msg && msg.type === 'active') {
        const next = Boolean(msg.value);
        if (!next) {
          this.writeFrame = 0;
        }
        this.active = next;
      }
    };
  }

  static floatToInt16(sample) {
    const clamped = sample < -1 ? -1 : sample > 1 ? 1 : sample;
    return clamped < 0 ? Math.round(clamped * 32768) : Math.round(clamped * 32767);
  }

  process(inputs) {
    if (!this.active) {
      return true;
    }

    const input = inputs[0];
    const ch0 = input && input[0] ? input[0] : null;
    const ch1 = input && input[1] ? input[1] : ch0;
    const quantumFrames = ch0 ? ch0.length : 128;

    let idx = 0;
    while (idx < quantumFrames) {
      const sL = ch0 ? ch0[idx] : 0;
      const sR = ch1 ? ch1[idx] : 0;
      const byteOffset = this.writeFrame * 4;
      this.view.setInt16(byteOffset, PcmUplinkProcessor.floatToInt16(sL), true);
      this.view.setInt16(byteOffset + 2, PcmUplinkProcessor.floatToInt16(sR), true);
      this.writeFrame += 1;
      idx += 1;

      if (this.writeFrame >= this.batchFrames) {
        const outBuf = this.buffer;
        const frames = this.writeFrame;
        this.port.postMessage(
          { pcm: outBuf, sampleRate, frames },
          [outBuf],
        );
        this.buffer = new ArrayBuffer(this.batchFrames * 4);
        this.view = new DataView(this.buffer);
        this.writeFrame = 0;
      }
    }

    return true;
  }
}

registerProcessor('pcm-uplink-processor', PcmUplinkProcessor);

/**
 * AudioWorkletProcessor: captures mono Float32 microphone input into 2048-frame
 * batches while active (capped at 6 seconds on the main thread). Zero MediaRecorder.
 */

class MicCaptureProcessor extends AudioWorkletProcessor {
  constructor() {
    super();
    this.recording = false;
    this.batchSize = 2048;
    this.chunk = new Float32Array(this.batchSize);
    this.writeIdx = 0;

    this.port.onmessage = (event) => {
      const msg = event.data;
      if (!msg || typeof msg !== 'object') return;
      if (msg.type === 'record') {
        const next = Boolean(msg.value);
        if (!next && this.recording && this.writeIdx > 0) {
          const tail = this.chunk.slice(0, this.writeIdx);
          this.port.postMessage({ samples: tail, sampleRate }, [tail.buffer]);
          this.chunk = new Float32Array(this.batchSize);
          this.writeIdx = 0;
        } else if (next) {
          this.writeIdx = 0;
        }
        this.recording = next;
      }
    };
  }

  process(inputs) {
    if (!this.recording) {
      return true;
    }
    const input = inputs[0];
    const ch0 = input && input[0] ? input[0] : null;
    if (!ch0) {
      return true;
    }

    for (let i = 0; i < ch0.length; i += 1) {
      this.chunk[this.writeIdx] = ch0[i];
      this.writeIdx += 1;
      if (this.writeIdx >= this.batchSize) {
        const out = this.chunk;
        this.port.postMessage({ samples: out, sampleRate }, [out.buffer]);
        this.chunk = new Float32Array(this.batchSize);
        this.writeIdx = 0;
      }
    }
    return true;
  }
}

registerProcessor('mic-capture-processor', MicCaptureProcessor);

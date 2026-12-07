"use strict";

function onlineInvite() {
  const room = /^\/signal\/([A-Za-z0-9_-]{43})\/$/.exec(location.pathname)?.[1];
  return room && location.protocol === "https:" ? new PairingSignal(`wss://${location.host}/signal`, room) : null;
}

class PairingSignal {
  constructor(url, room) {
    this.url = url;
    this.room = room;
    this.pending = new Map();
  }

  connect() {
    if (this.socket?.readyState === WebSocket.OPEN) return Promise.resolve(this.socket);
    if (this.opening) return this.opening;

    const socket = new WebSocket(this.url, ["lancam.v1", `room.${this.room}`]);
    this.socket = socket;
    this.opening = new Promise((resolve, reject) => {
      const unavailable = () => new Error("无法连接配对服务，请检查网络或从电脑重新扫码。");
      const timeout = setTimeout(() => {
        reject(unavailable());
        socket.close();
      }, 3500);
      socket.addEventListener("open", () => {
        clearTimeout(timeout);
        resolve(socket);
      });
      socket.addEventListener("close", () => {
        clearTimeout(timeout);
        reject(unavailable());
        if (this.socket === socket) this.socket = null;
        for (const [id, request] of this.pending) {
          if (request.socket === socket) this.finish(id, null, unavailable());
        }
      });
      socket.addEventListener("message", ({ data }) => {
        let reply;
        try { reply = JSON.parse(data); } catch { return; }
        if (this.pending.get(reply?.id)?.socket !== socket) return;
        const error = reply.status >= 200 && reply.status < 300 ? null : new Error(reply.error || "配对请求失败。");
        this.finish(reply.id, reply.data, error);
      });
    }).finally(() => { this.opening = null; });
    return this.opening;
  }

  finish(id, data, error) {
    const request = this.pending.get(id);
    if (!request) return;
    this.pending.delete(id);
    clearTimeout(request.timeout);
    request.signal?.removeEventListener("abort", request.abort);
    if (error) request.reject(error);
    else request.resolve(data);
  }

  async request(path, options) {
    options.signal?.throwIfAborted();
    const socket = await this.connect();
    options.signal?.throwIfAborted();
    const id = crypto.randomUUID();
    const body = options.body ? JSON.parse(options.body) : undefined;
    return new Promise((resolve, reject) => {
      const abort = () => this.finish(id, null, options.signal.reason);
      const timeout = setTimeout(() => this.finish(id, null, new Error("电脑没有响应配对请求，请重试。")), 10000);
      this.pending.set(id, { resolve, reject, timeout, abort, signal: options.signal, socket });
      options.signal?.addEventListener("abort", abort, { once: true });
      try { socket.send(JSON.stringify({ id, path, body })); }
      catch (error) { this.finish(id, null, error); }
    });
  }
}

(() => {
  "use strict";
  const send = globalThis.__idjHost;
  const parse = JSON.parse;
  const stringify = JSON.stringify;
  delete globalThis.__idjHost;

  function error(code, message) {
    const result = new Error(message);
    result.code = code;
    return result;
  }

  function call(operation, ...args) {
    const reply = parse(send(operation, stringify(args)));
    if (!reply.error) return reply.result;
    const message = String(reply.error);
    const split = message.indexOf("|");
    if (/^E_[A-Z_]+\|/.test(message)) {
      throw error(message.slice(0, split), message.slice(split + 1));
    }
    throw error("E_INTERNAL", message);
  }

  function node(id) {
    if (!id) return null;
    return {
      select: (css) => call("html.select", id, css, false).map(node),
      selectFirst: (css) => node(call("html.select", id, css, true)[0]),
      text: () => call("html.value", id, "text"),
      attr: (name) => call("html.value", id, "attr", name),
      tag: () => call("html.value", id, "tag"),
      html: () => call("html.value", id, "html"),
      outerHtml: () => call("html.value", id, "outerHtml"),
    };
  }

  const request = async (options) => call("http.request", options);
  const codec = {
    convert: (value, input, output) => call("codec.convert", value, input, output),
    hexEncode: (value) => call("codec.convert", value, "utf8", "hex"),
    base64Encode: (value) => call("codec.convert", value, "utf8", "base64"),
    base64Decode: (value) => call("codec.convert", value, "base64", "utf8"),
  };
  globalThis.host = {
    error,
    log() {},
    http: {
      request,
      get: (url, options) => request({ ...options, url, method: "GET" }),
      allowed: (url) => call("http.allowed", url),
    },
    url: {
      resolve: (base, path) => call("url.resolve", base, path),
    },
    html: { parse: (body) => node(call("html.parse", body)) },
    crypto: {
      md5: (data, options) => call("crypto.hash", "md5", data, options || {}),
      sha1: (data, options) => call("crypto.hash", "sha1", data, options || {}),
      sha256: (data, options) => call("crypto.hash", "sha256", data, options || {}),
      sha512: (data, options) => call("crypto.hash", "sha512", data, options || {}),
      hmac: (method, key, data, options) => call("crypto.hmac", method, key, data, options || {}),
      aes: (options) => call("crypto.aes", options),
      randomHex: (size) => call("crypto.random", size),
    },
    codec,
    storage: {
      get: (key) => call("storage.get", key),
      set: (key, value) => call("storage.set", key, value),
      remove: (key) => call("storage.remove", key),
    },
    settings: { get: (key) => call("settings.get", key) },
  };

  globalThis.__idjInvoke = async (action, args) => {
    const plugin = globalThis.__idjModule?.default;
    if (!plugin || typeof plugin !== "object") throw error("E_PARSE", "插件缺少默认导出");
    if (action === "validate") {
      const missing = args.filter((name) => typeof plugin[name] !== "function");
      if (missing.length) throw error("E_PARSE", "插件缺少入口 " + missing.join(", "));
      return "{}";
    }
    if (typeof plugin.init === "function") await plugin.init({});
    if (typeof plugin[action] !== "function") throw error("E_UNSUPPORTED", "插件不支持该操作");
    const result = await plugin[action](args);
    return stringify(result ?? null);
  };
})();

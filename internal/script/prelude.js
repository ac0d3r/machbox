// Runs before the plugin's script, with the host's functions, and returns
// what answers a request: JSON in, JSON out. Standard JavaScript only, so
// that the engine can be replaced.
(function (hostLog, hostFile) {
  "use strict";
  const { parse, stringify } = JSON;
  const text = (v) =>
    typeof v === "string" ? v : v instanceof Error ? String(v) : (stringify(v) ?? String(v));

  globalThis.log = function log(...args) {
    hostLog(args.map(text).join(" "));
  };
  globalThis.file = function file(path) {
    return hostFile(String(path));
  };
  globalThis.response = function response(body = "", options = {}) {
    if (typeof body !== "string") {
      throw new TypeError("response: the body must be a string (JSON.stringify an object)");
    }
    for (const name of Object.keys(options)) {
      if (name !== "status" && name !== "headers") {
        throw new TypeError(`response: unknown option ${name}`);
      }
    }
    return { body, status: options.status, headers: options.headers };
  };

  return function (handle, request) {
    const result = handle(parse(request));
    if (result instanceof Promise) {
      throw new TypeError("handle must not be async");
    }
    if (result === null || typeof result !== "object") {
      throw new TypeError("handle must return response(...)");
    }
    return stringify(result);
  };
})

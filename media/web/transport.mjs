// API paths and request keys come only from the generated operation table.
export class MediaError extends Error {
  constructor(status, data) {
    const code = typeof data?.error === "string" ? data.error : "http_error";
    super(code);
    this.name = "MediaError";
    this.status = status;
    this.code = code;
    this.field = data?.field;
    this.details = data?.details;
  }
}

export function bind(routes, base, options = {}) {
  if (!/^(\/[A-Za-z0-9_-]+)+$/.test(base))
    throw new TypeError("Invalid media mount");
  const send = options.fetch ?? globalThis.fetch.bind(globalThis);
  const api = Object.create(null);
  for (const [
    id,
    method,
    pattern,
    query,
    header,
    required,
    bodyType,
    requiredUnlessForm = [],
  ] of routes) {
    api[id] = async (args = {}) => {
      for (const key of required) {
        if (args[key] == null) throw new TypeError("Missing " + key);
      }
      for (const key of requiredUnlessForm) {
        const inForm = args.body instanceof FormData && args.body.has(key);
        if (args[key] == null && !inForm)
          throw new TypeError("Missing " + key);
      }
      const path = pattern.replace(/\{(\w+)\}/g, (_, key) => {
        const value = String(args[key]);
        if (!/^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/.test(value))
          throw new TypeError("Invalid " + key);
        return encodeURIComponent(value);
      });
      const params = new URLSearchParams();
      for (const key of query) {
        if (args[key] != null) params.set(key, String(args[key]));
      }
      const headers = new Headers(options.headers?.());
      headers.set("Accept", "application/json");
      if (options.detailed !== false) headers.set("X-Media-Errors", "detailed");
      for (const key of header) {
        if (args[key] != null) headers.set(key, String(args[key]));
      }
      let body;
      if (bodyType === "json") {
        headers.set("Content-Type", "application/json");
        body = JSON.stringify(args.body);
      } else if (bodyType) {
        body = args.body;
        if (body instanceof FormData) {
          if (bodyType !== "form") throw new TypeError("Expected raw bytes");
          headers.delete("Content-Type");
        } else {
          if (
            bodyType === "form" &&
            typeof File !== "undefined" &&
            body instanceof File &&
            !params.has("filename") &&
            !headers.has("Content-Disposition")
          ) {
            params.set("filename", body.name);
          }
          headers.set("Content-Type", "application/octet-stream");
        }
      }
      const response = await send(
        base + path + (params.size ? "?" + params : ""),
        {
          method,
          headers,
          body,
          signal: args.signal,
          credentials: "same-origin",
          mode: "same-origin",
          redirect: "error",
          cache: "no-store",
        },
      );
      if (!response.ok) {
        const data = await response.json().catch(() => undefined);
        throw new MediaError(response.status, data);
      }
      return response.status === 204 ? undefined : response.json();
    };
  }
  return Object.freeze(api);
}

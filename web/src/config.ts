/** Runtime config from /config.json, so one image serves any public URL. */
export interface AppConfig {
  publicURL: string;
  authority: string;
  clientId: string;
}

let cached: Promise<AppConfig> | undefined;

/** Loads the runtime config served by the web server at /config.json. */
export function loadConfig(): Promise<AppConfig> {
  cached ??= fetchConfig().catch((err: unknown) => {
    cached = undefined;
    throw err;
  });
  return cached;
}

async function fetchConfig(): Promise<AppConfig> {
  const res = await fetch("/config.json", { cache: "no-store" });
  if (!res.ok) {
    throw new Error(`config.json: HTTP ${res.status}`);
  }
  const body = (await res.json()) as Partial<AppConfig>;
  const { publicURL, authority, clientId } = body;
  if (!publicURL || !authority || !clientId) {
    throw new Error("config.json: missing publicURL, authority or clientId");
  }
  return { publicURL, authority, clientId };
}

import type { Schema } from '$lib/api';

/**
 * Plex PIN sign-in, run in the browser (IAM-041): create a PIN at plex.tv,
 * let the user approve it at app.plex.tv in a popup, then poll the PIN until
 * plex.tv attaches a token. The token goes only to this server, which
 * validates it with plex.tv and discards it (IAM-042).
 */
const plexTV = 'https://plex.tv';
const product = 'Bonnyread';
const clientKey = 'bonnyread.plexClientIdentifier';
const pollInterval = 1000;
const pinLifetime = 5 * 60 * 1000;

/** A per-browser Plex client identifier, kept in localStorage. */
export function plexClientIdentifier(storage: Storage = localStorage): string {
  let id = storage.getItem(clientKey);
  if (!id) {
    id = crypto.randomUUID();
    storage.setItem(clientKey, id);
  }
  return id;
}

function plexHeaders(clientID: string): HeadersInit {
  return { Accept: 'application/json', 'X-Plex-Product': product, 'X-Plex-Client-Identifier': clientID };
}

export function plexAuthURL(clientID: string, code: string): string {
  const params = new URLSearchParams({ clientID, code, 'context[device][product]': product });
  return `https://app.plex.tv/auth#?${params.toString()}`;
}

type Pin = { id: number; code: string; authToken?: string | null };

async function readPin(response: Response): Promise<Pin> {
  if (!response.ok) throw new Error(`plex.tv answered ${response.status}. Try again.`);
  return (await response.json()) as Pin;
}

/**
 * Runs the PIN flow in popup, which the caller opened synchronously in the
 * click handler so popup blockers allow it. Resolves with the Plex token.
 */
export async function plexPinToken(popup: Window, signal?: AbortSignal, fetcher: typeof fetch = fetch): Promise<string> {
  const clientID = plexClientIdentifier();
  try {
    const pin = await readPin(await fetcher(`${plexTV}/api/v2/pins?strong=true`, { method: 'POST', headers: plexHeaders(clientID), signal }));
    popup.location.href = plexAuthURL(clientID, pin.code);
    const deadline = Date.now() + pinLifetime;
    while (Date.now() < deadline) {
      await new Promise((resolve) => setTimeout(resolve, pollInterval));
      if (signal?.aborted) throw new Error('Plex sign-in was cancelled.');
      const current = await readPin(await fetcher(`${plexTV}/api/v2/pins/${pin.id}`, { headers: plexHeaders(clientID), signal }));
      if (current.authToken) return current.authToken;
      if (popup.closed) throw new Error('The Plex window was closed before sign-in finished.');
    }
    throw new Error('The Plex sign-in expired. Try again.');
  } finally {
    if (!popup.closed) popup.close();
  }
}

export const mediaServerKindLabels: Record<Schema['MediaServerKind'], string> = {
  plex: 'Plex', jellyfin: 'Jellyfin', emby: 'Emby'
};

export const signInPolicyLabels: Record<Schema['MediaServerSignInPolicy'], string> = {
  off: 'Off', existing_users: 'Existing users only', anyone_with_access: 'Anyone with access to the server'
};

import type { Schema } from '$lib/api';

/** Codes the OIDC callback puts in `#signin-error=` (completeOidcSignIn). */
export const signInErrorMessages: Record<string, string> = {
  no_role: 'Your account has no role on this server. Ask the Owner to map one of your groups to a role.',
  not_provisioned: 'Your account is not set up on this server. Ask the Owner to add you.',
  disabled: 'Your account is disabled on this server.',
  provider_unavailable: 'The sign-in provider is unavailable. Try again later or use another sign-in method.',
  login_throttled: 'Too many sign-in attempts. Wait a moment and try again.',
  not_found: 'That sign-in provider no longer exists.',
  invalid_credentials: 'The sign-in could not be completed. Try again.'
};

/** Reads and removes a `#signin-error=<code>` left by the OIDC callback. */
export function takeSignInError(location: Location, history: History): string {
  const match = /^#signin-error=([a-z_]+)$/.exec(location.hash);
  if (!match) return '';
  history.replaceState(history.state, '', location.pathname + location.search);
  return signInErrorMessages[match[1] ?? ''] ?? signInErrorMessages.invalid_credentials ?? '';
}

export function oidcStartURL(base: string, slug: string) {
  return `${base}/api/v1/auth/oidc/${encodeURIComponent(slug)}/start`;
}

export type GroupRuleDraft = { claimValue: string; role: Schema['AssignableRole'] };

const assignable: Schema['AssignableRole'][] = ['admin', 'manager', 'member', 'requester', 'viewer'];

/** Parses one `group = role` rule per line. */
export function parseGroupRules(text: string): GroupRuleDraft[] {
  const rules: GroupRuleDraft[] = [];
  for (const [index, raw] of text.split('\n').entries()) {
    const line = raw.trim();
    if (!line) continue;
    const at = line.lastIndexOf('=');
    const claimValue = line.slice(0, at).trim();
    const role = line.slice(at + 1).trim().toLowerCase() as Schema['AssignableRole'];
    if (at < 1 || !claimValue || !assignable.includes(role)) {
      throw new Error(`Line ${index + 1}: write “group = role”, where role is ${assignable.join(', ')}.`);
    }
    rules.push({ claimValue, role });
  }
  return rules;
}

export function formatGroupRules(rules: Schema['GroupRule'][]): string {
  return rules.map((rule) => `${rule.claimValue} = ${rule.role}`).join('\n');
}

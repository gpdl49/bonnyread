import type { Schema } from '$lib/api';

export type Role = Schema['Role'];

function split(permission: string) {
  const [resource = '', rest = ''] = splitOnce(permission);
  const [action = '', facet = ''] = splitOnce(rest);
  return { resource, action, facet };
}

function splitOnce(value: string) {
  const index = value.indexOf(':');
  return index < 0 ? [value, ''] : [value.slice(0, index), value.slice(index + 1)];
}

/**
 * Mirrors the server's `Allows` (internal/httpapi/auth_principal.go): `*` grants
 * everything, a grant `resource:*` covers every action of the resource, and a
 * grant without a facet covers every facet. A requested `resource:*` is covered
 * only by a grant of the whole resource. The UI only hides controls; the server
 * still decides.
 */
export function allows(grants: readonly string[], permission: string) {
  const wanted = split(permission);
  return grants.some((grant) => {
    if (grant === '*') return true;
    const held = split(grant);
    return held.resource === wanted.resource &&
      (held.action === '*' || held.action === wanted.action) &&
      (held.facet === '' || held.facet === wanted.facet);
  });
}

export function can(principal: Schema['Principal'] | undefined, permission: string) {
  return Boolean(principal && allows(principal.permissions, permission));
}

export const roleLabels: Record<Role, string> = {
  owner: 'Owner',
  admin: 'Admin',
  manager: 'Manager',
  member: 'Member',
  requester: 'Requester',
  viewer: 'Viewer',
  service: 'Service account'
};

const humanRoles: Role[] = ['owner', 'admin', 'manager', 'member', 'requester', 'viewer'];

/** Only an Owner (or a `*` grant) may hand out the Owner and Admin roles. */
export function isOwner(principal: Schema['Principal'] | undefined) {
  return Boolean(principal && (principal.user.role === 'owner' || principal.permissions.includes('*')));
}

export function assignableRoles(principal: Schema['Principal'] | undefined): Role[] {
  return isOwner(principal) ? humanRoles : humanRoles.filter((role) => role !== 'owner' && role !== 'admin');
}

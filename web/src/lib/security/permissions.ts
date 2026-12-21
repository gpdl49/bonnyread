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

/** Only an Owner manages Owner and Admin assignments; the server enforces the same rule. */
export function managesRole(principal: Schema['Principal'] | undefined, role: Role) {
  return isOwner(principal) || (role !== 'owner' && role !== 'admin');
}

export type ScopeKind = Schema['ScopeKind'];

export const scopeKinds: ScopeKind[] = ['movie', 'tv', 'music', 'book', 'comic'];

export const kindLabels: Record<ScopeKind, string> = { movie: 'Movies', tv: 'TV', music: 'Music', book: 'Books', comic: 'Comics' };

// RoleAssignment exposes the role and scope, while Principal exposes the union
// of grants narrowed by the credential. Match the library roles from IAM-071
// against the same assignment that covers the ungrouped TV catalog.
const tvLibraryRoles: Record<'library:read' | 'library:create' | 'library:update', readonly Role[]> = {
  'library:read': ['owner', 'admin', 'manager', 'member', 'viewer', 'service'],
  'library:create': ['owner', 'admin', 'manager', 'service'],
  'library:update': ['owner', 'admin', 'manager', 'service']
};

export function canAccessTV(principal: Schema['Principal'] | undefined, permission: keyof typeof tvLibraryRoles) {
  return Boolean(can(principal, permission) && principal?.assignments.some(({ role, kinds, libraryGroupIds }) =>
    tvLibraryRoles[permission].includes(role) && libraryGroupIds.length === 0 &&
    (kinds.length === 0 || kinds.includes('tv'))));
}

type TVAcquisitionPermission = 'library:execute:search' | 'library:execute:grab' | 'library:execute:import' | 'activity:read';

const tvAcquisitionRoles: Record<TVAcquisitionPermission, readonly Role[]> = {
  'library:execute:search': ['owner', 'admin', 'manager', 'member', 'service'],
  'library:execute:grab': ['owner', 'admin', 'manager', 'service'],
  'library:execute:import': ['owner', 'admin', 'manager', 'service'],
  'activity:read': ['owner', 'admin', 'manager', 'member', 'viewer', 'service']
};

export function canAccessTVAcquisition(principal: Schema['Principal'] | undefined, permission: keyof typeof tvAcquisitionRoles) {
  // Acquisition commands are authorized against the episode slot's current root.
  // Import retry also checks the journaled root on the server.
  // Activity is scoped to the ungrouped TV target.
  return Boolean(can(principal, permission) && principal?.assignments.some(({ role, kinds, libraryGroupIds }) =>
    tvAcquisitionRoles[permission].includes(role) && (kinds.length === 0 || kinds.includes('tv')) &&
    (permission !== 'activity:read' || libraryGroupIds.length === 0)));
}

const sourceLabels: Record<Schema['RoleAssignment']['source'], string> = {
  manual: 'Manual',
  oidc_group: 'From an OIDC group',
  forward_auth_group: 'From a forward-auth group',
  media_server_default: 'Media server default'
};

/**
 * One line describing an assignment's role and scope. No kinds means every
 * media kind except adult content; no library groups means every group.
 */
export function assignmentSummary(assignment: Schema['RoleAssignment'], groupName: (id: string) => string | undefined) {
  const parts: string[] = [roleLabels[assignment.role]];
  parts.push(assignment.kinds.length ? assignment.kinds.map((kind) => kindLabels[kind]).join(', ') : 'All media kinds');
  parts.push(assignment.libraryGroupIds.length ?
    assignment.libraryGroupIds.map((id) => groupName(id) ?? `Library group ${id.slice(0, 8)}`).join(', ') :
    'All library groups');
  if (assignment.adult) parts.push('Adult content');
  if (assignment.ownership === 'own') parts.push('Own requests only');
  if (assignment.source !== 'manual') parts.push(sourceLabels[assignment.source]);
  return parts.join(' · ');
}

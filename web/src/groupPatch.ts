// Toast wording for a group PATCH (pure — no JSX, so `node --test` can pin
// it; the AdminModels page builds the message through this). The rule: the
// toast must be honest about whichever part of the GroupPatch was actually
// sent — a flat if-chain, no nested ternaries (repo style).
import type { GroupPatch } from './api';

export function groupPatchToast(groupName: string, p: GroupPatch): string {
  if (p.name !== undefined) return `Group renamed to “${p.name}”.`;
  if (p.members !== undefined) return `Group “${groupName}” members updated.`;
  if (p.expose_members !== undefined) {
    return `Group “${groupName}” members ${p.expose_members ? 'exposed (public)' : 'hidden (internal)'}.`;
  }
  if (p.enabled !== undefined) {
    return `Group “${groupName}” ${p.enabled ? 'enabled' : 'disabled'}.`;
  }
  // No known field: never claim a specific change (an empty or future-only
  // PATCH must not toast "disabled").
  return `Group “${groupName}” updated.`;
}

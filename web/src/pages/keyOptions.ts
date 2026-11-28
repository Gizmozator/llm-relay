// Shared Key-dropdown options loader (#44 ocr round): the personal scope
// lists the caller's own keys; the admin scope lists the picked user's keys
// (cascading) and nothing at all until a user is picked. Lives apart from
// usageKey.ts because that module stays import-free so `node --test` can
// type-strip it; this one needs the api client.
import { api } from '../api';

/** What a Key dropdown option needs — the minimal shape both surfaces
 *  provide (own keys carry more, the admin list carries exactly this;
 *  review round #44: no prefix on the cross-user surface). */
export type KeyOption = { id: number; name: string; revoked_at: string | null };

export async function loadKeyOptions(admin: boolean, userId: number | ''): Promise<KeyOption[]> {
  if (!admin) return (await api.keys()).keys;
  if (userId === '') return [];
  return (await api.adminKeys(userId)).keys;
}

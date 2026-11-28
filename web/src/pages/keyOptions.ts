// Shared Key-dropdown options loader (#44 ocr round): the personal scope
// lists the caller's own keys; the admin scope lists the picked user's keys
// (cascading) and nothing at all until a user is picked. Lives apart from
// usageKey.ts because that module stays import-free so `node --test` can
// type-strip it; this one needs the api client.
import { api } from '../api';
import type { ApiKey } from '../api';

export async function loadKeyOptions(admin: boolean, userId: number | ''): Promise<ApiKey[]> {
  if (!admin) return (await api.keys()).keys;
  if (userId === '') return [];
  return (await api.adminKeys(userId)).keys;
}

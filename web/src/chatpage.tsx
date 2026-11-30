import { createContext, useContext, useState } from 'react';
import type { ReactNode } from 'react';
import { api } from './api';
import { useInstanceValue } from './useInstanceValue';

/**
 * The CHAT_PAGE flag as shared state (#87): the sidebar's "Chat" entry and
 * the page itself gate on it, so an off deployment hides the surface exactly
 * like the API 404s it. Same machinery as UserBackendsProvider (#35/#50):
 * one load keyed on navigation via useInstanceValue, fail-closed until the
 * first load lands — minus the `saved` channel, because this flag is
 * deployment config (env), not a runtime setting: nothing in the app ever
 * mutates it.
 */
const ChatPageContext = createContext<boolean>(false);

export function ChatPageProvider({ children }: { children: ReactNode }) {
  const [enabled, setEnabled] = useState(false);

  useInstanceValue({
    load: () => api.info(),
    apply: (i) => setEnabled(i.chat_page === true),
    reset: () => setEnabled(false),
    onError: () => {
      /* The sidebar has no banner surface worth dirtying; a failure keeps
         the entry hidden (fail-closed on the first load, like the API gate
         itself). A later failed reload keeps the last known value. */
    },
  });

  return <ChatPageContext.Provider value={enabled}>{children}</ChatPageContext.Provider>;
}

export function useChatPage(): boolean {
  return useContext(ChatPageContext);
}

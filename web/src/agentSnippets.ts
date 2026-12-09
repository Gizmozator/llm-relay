/**
 * The copyable snippets the Agent guide shows (MCP client config + the curl
 * fallbacks), built here rather than in the page so `node --test` can assert
 * their shape — the MCP block in particular is JSON a user pastes into a
 * client, so a wrong header spelling is a silent 401, not a compile error.
 *
 * Content mirrors the embedded guide at {relay}/v1/agent-guide
 * (internal/proxy/agent-guide.md); keep the two in sync.
 */
import { apiUrl, AUTH_HEADER, AUTH_VALUE, relayBase, relayUrl } from './relayurl.ts';

export interface AgentSnippets {
  /** Public markdown URL to hand to an agent. */
  guideUrl: string;
  /** MCP client config, pretty-printed, ready to paste. */
  mcpConfig: string;
  utilizationCurl: string;
  modelsCurl: string;
  chatCurl: string;
}

const EMPTY: AgentSnippets = {
  guideUrl: '',
  mcpConfig: '',
  utilizationCurl: '',
  modelsCurl: '',
  chatCurl: '',
};

/** POSIX shell single-quote wrap (#227): everything between the quotes is
 *  literal, except a single quote itself — which closes the literal, is
 *  escaped ('\') and reopens it. The relay root is operator-configured text
 *  that lands in curl snippets operators paste into THEIR shells; unquoted,
 *  metacharacters in it ($(…), backticks, ;) would execute there. Only the
 *  shell-pasted lines take this — the MCP config is JSON, guideUrl a link. */
export function shQuoted(value: string): string {
  return `'${value.split("'").join("'\\''")}'`;
}

/** Builds every snippet from the relay's public root ('' ⇒ all empty, the
 *  page then shows its own "not configured" affordance). */
export function agentSnippets(relayUrlValue: string | null | undefined): AgentSnippets {
  const relay = relayBase(relayUrlValue);
  if (!relay) return EMPTY;
  // The MCP config is a header MAP, so it takes the header VALUE; the curl
  // snippets pass a header LINE to -H. Swapping the two is the bug (#50 ocr).
  const mcpConfig = JSON.stringify(
    {
      mcpServers: {
        'llm-relay': {
          type: 'http',
          url: relayUrl(relay, 'mcp'),
          headers: { Authorization: AUTH_VALUE },
        },
      },
    },
    null,
    2,
  );
  return {
    guideUrl: apiUrl(relay, 'agent-guide'),
    mcpConfig,
    utilizationCurl: `curl -s ${shQuoted(apiUrl(relay, 'utilization'))} \\\n  -H "${AUTH_HEADER}"`,
    modelsCurl: `curl -s ${shQuoted(apiUrl(relay, 'models'))} \\\n  -H "${AUTH_HEADER}"`,
    chatCurl:
      `curl -s ${shQuoted(apiUrl(relay, 'chat/completions'))} \\\n  -H "${AUTH_HEADER}"` +
      ' \\\n  -H "Content-Type: application/json"' +
      " \\\n  -d '{\n    \"model\": \"halogen-flash\",\n    \"messages\": [{ \"role\": \"user\", \"content\": \"Hello!\" }],\n    \"max_tokens\": 100\n  }'",
  };
}

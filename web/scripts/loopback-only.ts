// Keeps the development and preview servers of Vite on the loopback
// interface. Both proxy /api to the development server of the contract
// (devserver/), which checks no credential: whoever can reach Vite can reach
// it. Vite decides the address after reading the command line, so
// "vite --host" or "--host 0.0.0.0" would override the configuration file;
// this plugin reads the result and stops the start instead.
//
// It also keeps Vite's own Host header check as it ships: with no name
// added to server.allowedHosts Vite answers only localhost, names under
// .localhost and IP addresses, which is what stops a page of another site
// whose name was re-pointed at 127.0.0.1 (DNS rebinding). Vite itself adds
// the address it serves on to that list; nothing else may be in it. Vite
// skips the check under HTTPS, so HTTPS is refused as well.

import type { Plugin } from "vite";

const loopback = new Set(["127.0.0.1", "::1", "[::1]"]);

interface Listening {
  host?: string | boolean;
  allowedHosts?: string[] | true;
  https?: unknown;
}

// hostRefusal says why this address may not be served on, or returns "".
function hostRefusal(name: string, options: Listening): string {
  if (typeof options.host !== "string" || !loopback.has(options.host)) {
    return `${name}.host is ${JSON.stringify(options.host)}: only 127.0.0.1 or ::1. The API proxy leads to a server that checks no credential, so --host would open it to the network.`;
  }
  return "";
}

// refusal says why these options may not start a server, or returns "".
export function refusal(name: string, options: Listening): string {
  const why = hostRefusal(name, options);
  if (why) {
    return why;
  }
  if (!Array.isArray(options.allowedHosts) || !options.allowedHosts.every((host) => loopback.has(host))) {
    return `${name}.allowedHosts is ${JSON.stringify(options.allowedHosts)}: no name may be added, so that only localhost and IP addresses are answered.`;
  }
  if (options.https) {
    return `${name}.https is set: Vite does not check the Host header under HTTPS.`;
  }
  return "";
}

export function loopbackOnly(): Plugin {
  return {
    name: "minosd:loopback-only",
    configResolved(config) {
      const both = [["server", config.server], ["preview", config.preview]] as const;
      // The addresses first: Vite adds each to the allowed names of both
      // servers, and the message should name the cause.
      const why =
        both.map(([name, options]) => hostRefusal(name, options)).find(Boolean) ??
        both.map(([name, options]) => refusal(name, options)).find(Boolean);
      if (why) {
        throw new Error(`refusing to start: ${why}`);
      }
    },
  };
}

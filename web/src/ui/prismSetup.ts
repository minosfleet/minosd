// Prism highlights every element with a language class when it loads, unless
// told it is used by hand. Imported before Prism itself.

(globalThis as { Prism?: unknown }).Prism = { manual: true, disableWorkerMessageHandler: true };

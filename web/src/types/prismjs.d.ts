// The part of Prism (prismjs, MIT) the read views use: its tokenizer and
// the YAML grammar, which registers itself on the global Prism.

declare module "prismjs/components/prism-core" {
  export interface Token {
    type: string;
    content: string | Token | (string | Token)[];
    alias?: string | string[];
  }
  export type Grammar = Record<string, unknown>;
  const Prism: {
    languages: Record<string, Grammar | undefined>;
    tokenize(text: string, grammar: Grammar): (string | Token)[];
  };
  export default Prism;
}

declare module "prismjs/components/prism-yaml";

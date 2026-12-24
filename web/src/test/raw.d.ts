// A file read as text, by Vite's ?raw.
declare module "*.yaml?raw" {
  const text: string;
  export default text;
}

import { beforeEach, expect, test } from "vitest";
import { forgetAll, forgetCluster, forgetTyped, notePerson } from "./browserstore";

function fill(): void {
  localStorage.clear();
  for (const id of ["c1", "c2"]) {
    localStorage.setItem(`minosd.kubeconfig.${id}`, "~/k");
    localStorage.setItem(`minosd.kubeContext.${id}`, "ctx");
    localStorage.setItem(`minosd.talosconfig.${id}`, "~/t");
    localStorage.setItem(`minosd.talosContext.${id}`, "ctx");
  }
  localStorage.setItem("minosd.columns.machines", "[]");
  localStorage.setItem("minosd.theme", "dark");
}

const keys = (): string[] => Object.keys(localStorage).sort();

beforeEach(fill);

test("a removed cluster's typed paths go, the other cluster's stay", () => {
  forgetCluster("c1");
  expect(keys().filter((k) => k.endsWith(".c1"))).toEqual([]);
  expect(keys().filter((k) => k.endsWith(".c2"))).toHaveLength(4);
});

test("sign-out forgets what was typed and keeps the layout", () => {
  forgetTyped();
  expect(keys()).toEqual(["minosd.columns.machines", "minosd.theme"]);
});

test("forgetting everything keeps only the theme", () => {
  forgetAll();
  expect(keys()).toEqual(["minosd.theme"]);
});

test("another person in this browser does not see what the last one typed", () => {
  notePerson("u1");
  expect(localStorage.getItem("minosd.kubeconfig.c1")).toBe("~/k");
  notePerson("u1");
  expect(localStorage.getItem("minosd.kubeconfig.c1")).toBe("~/k");
  notePerson("u2");
  expect(keys()).toEqual(["minosd.columns.machines", "minosd.person", "minosd.theme"]);
});

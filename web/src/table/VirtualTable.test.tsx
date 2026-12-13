import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { MemoryRouter, useLocation } from "react-router";
import { describe, expect, it, vi } from "vitest";

import type { Page } from "../api/paged";
import { KeysContext, type ListKeys } from "../shell/keys";
import { MAX_ROWS, VirtualTable, type Column } from "./VirtualTable";

interface Row {
  id: string;
  name: string;
}

const all: Row[] = Array.from({ length: 1000 }, (_, i) => ({ id: `r${i}`, name: `row-${String(i).padStart(4, "0")}` }));

/** A server of 1,000 rows in pages of 100, sorted by name either way. */
function server() {
  const calls: { cursor: string | undefined; sort: string }[] = [];
  const page = (sort: string) => async (cursor: string | undefined): Promise<Page<Row>> => {
    calls.push({ cursor, sort });
    const rows = sort === "-name" ? [...all].reverse() : all;
    const from = cursor ? Number(cursor) : 0;
    const next = from + 100 < rows.length ? String(from + 100) : undefined;
    return { items: rows.slice(from, from + 100), ...(next ? { nextCursor: next } : {}) };
  };
  return { calls, page };
}

const columns: Column<Row>[] = [
  { id: "name", header: "Name", width: "200px", sort: "name", cell: (r) => r.name },
  { id: "id", header: "Id", width: "100px", cell: (r) => r.id },
];

function Harness({ srv, listRef }: { srv: ReturnType<typeof server>; listRef: { current: ListKeys | null } }) {
  const [sort, setSort] = useState("name");
  return (
    <KeysContext.Provider value={{ setList: (l) => (listRef.current = l), openPalette() {}, openKeys() {} }}>
      <VirtualTable<Row>
        label="Rows"
        queryKey={["rows", sort]}
        fetchPage={srv.page(sort)}
        columns={columns}
        rowKey={(r) => r.id}
        rowHref={(r) => `/rows/${r.id}`}
        sort={sort}
        onSort={setSort}
        height="900px"
        empty="none"
        initialRect={{ width: 1000, height: 900 }}
      />
    </KeysContext.Provider>
  );
}

function setup() {
  const srv = server();
  const list: { current: ListKeys | null } = { current: null };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <Harness srv={srv} listRef={list} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  const rows = () => view.container.querySelectorAll("tbody tr[data-index]");
  return { srv, list, view, rows };
}

describe("VirtualTable", () => {
  it(`keeps at most ${MAX_ROWS} rows in the page, wherever the viewer scrolls`, async () => {
    const { rows, view } = setup();
    await screen.findByText("row-0000");
    expect(rows().length).toBeGreaterThan(20);
    expect(rows().length).toBeLessThanOrEqual(MAX_ROWS);

    const box = view.container.querySelector<HTMLElement>(".tw");
    if (!box) {
      throw new Error("no scroll box");
    }
    for (const top of [3200, 6400, 12000]) {
      act(() => {
        box.scrollTop = top;
        fireEvent.scroll(box);
      });
      await waitFor(() => expect(rows().length).toBeGreaterThan(0));
      expect(rows().length).toBeLessThanOrEqual(MAX_ROWS);
    }
  });

  it("asks the server for the next page before the end is reached, never for all of it", async () => {
    const { srv, view } = setup();
    await screen.findByText("row-0000");
    expect(srv.calls).toEqual([{ cursor: undefined, sort: "name" }]);
    const box = view.container.querySelector<HTMLElement>(".tw");
    act(() => {
      if (box) {
        box.scrollTop = 100 * 32 - 900;
        fireEvent.scroll(box);
      }
    });
    await waitFor(() => expect(srv.calls).toContainEqual({ cursor: "100", sort: "name" }));
    expect(srv.calls.length).toBeLessThan(4);
  });

  it("sorts on the server: a header asks for the other order, and the table shows what came back", async () => {
    const { srv } = setup();
    await screen.findByText("row-0000");
    const header = screen.getByRole("columnheader", { name: /Name/ });
    expect(header.getAttribute("aria-sort")).toBe("ascending");
    fireEvent.click(screen.getByRole("button", { name: /Name/ }));
    await screen.findByText("row-0999");
    expect(srv.calls.at(-1)).toEqual({ cursor: undefined, sort: "-name" });
    expect(screen.getByRole("columnheader", { name: /Name/ }).getAttribute("aria-sort")).toBe("descending");
  });

  it("moves the chosen row with j and k and focuses its link", async () => {
    const { list, view } = setup();
    await screen.findByText("row-0000");
    const onClick = vi.fn((e: Event) => e.preventDefault());
    view.container.addEventListener("click", onClick);
    // From no row chosen: down to the first, the second, the third, up to the second.
    act(() => list.current?.move(1));
    act(() => list.current?.move(1));
    act(() => list.current?.move(1));
    act(() => list.current?.move(-1));
    await waitFor(() => expect(view.container.querySelector('tr[aria-current="true"]')?.getAttribute("data-index")).toBe("1"));
    expect(document.activeElement?.textContent).toBe("row-0001");
    act(() => list.current?.open());
    expect(onClick).toHaveBeenCalled();
  });
});

describe("VirtualTable columns", () => {
  it("lets every column be widened from its header and keeps the width", async () => {
    localStorage.clear();
    const { view } = setup();
    await screen.findByText("row-0000");
    expect(screen.getByRole("separator", { name: "Width of Name" })).toBeTruthy();
    expect(screen.getByRole("separator", { name: "Width of Id" })).toBeTruthy();
    const col = () => view.container.querySelector<HTMLTableColElement>('col[data-col="name"]');
    expect(col()?.style.width).toBe("200px");
    localStorage.setItem("minosd.columns.name,id", JSON.stringify({ name: 260 }));
    view.unmount();
    const again = setup();
    await screen.findByText("row-0000");
    const kept = again.view.container.querySelector<HTMLTableColElement>('col[data-col="name"]');
    expect(kept?.style.width).toBe("260px");
    fireEvent.keyDown(screen.getByRole("separator", { name: "Width of Name" }), { key: "ArrowRight" });
    expect(kept?.style.width).toBe("270px");
    expect(JSON.parse(localStorage.getItem("minosd.columns.name,id") ?? "{}")).toEqual({ name: 270 });
    localStorage.clear();
  });
});

describe("VirtualTable without row links", () => {
  it("moves the focus to the row itself, and shows the end row after the last page", async () => {
    const srv = server();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const list: { current: ListKeys | null } = { current: null };
    const few: Row[] = all.slice(0, 3);
    const view = render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <KeysContext.Provider value={{ setList: (l) => (list.current = l), openPalette() {}, openKeys() {} }}>
            <VirtualTable<Row>
              label="Few"
              queryKey={["few"]}
              fetchPage={async () => ({ items: few })}
              columns={columns}
              rowKey={(r) => r.id}
              sort="name"
              onSort={() => {}}
              height="400px"
              empty="none"
              endRow={<span>the end of the record</span>}
              initialRect={{ width: 1000, height: 400 }}
            />
          </KeysContext.Provider>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    await screen.findByText("row-0000");
    expect(view.container.querySelectorAll("tbody a")).toHaveLength(0);
    expect(await screen.findByText("the end of the record")).toBeTruthy();
    act(() => list.current?.move(1));
    await waitFor(() => expect(document.activeElement?.getAttribute("data-index")).toBe("0"));
    act(() => list.current?.move(5));
    await waitFor(() => expect(document.activeElement?.getAttribute("data-index")).toBe("2"));
    expect(srv.calls).toHaveLength(0);
  });
});

describe("VirtualTable rows that open their object", () => {
  function Where() {
    const l = useLocation();
    return <output data-testid="where">{l.pathname}</output>;
  }
  const pressed = vi.fn();
  const withButton: Column<Row>[] = [
    ...columns,
    {
      id: "act",
      header: "Act",
      width: "80px",
      cell: (r) => (
        <button type="button" onClick={() => pressed(r.id)}>
          Act {r.id}
        </button>
      ),
    },
  ];
  function open() {
    const srv = server();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={["/rows"]}>
          <VirtualTable<Row>
            label="Rows"
            queryKey={["rows", "go"]}
            fetchPage={srv.page("name")}
            columns={withButton}
            rowKey={(r) => r.id}
            rowHref={(r) => `/rows/${r.id}`}
            sort="name"
            onSort={() => {}}
            height="900px"
            empty="none"
            keyboard={false}
            initialRect={{ width: 1000, height: 900 }}
          />
          <Where />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const where = () => screen.getByTestId("where").textContent;
    const idCell = (id: string) => [...view.container.querySelectorAll("tbody td")].find((td) => td.textContent === id) as HTMLElement;
    return { where, idCell };
  }

  it("opens the row's object from a click on any cell", async () => {
    const { where, idCell } = open();
    await screen.findByText("row-0002");
    fireEvent.click(idCell("r2"));
    expect(where()).toBe("/rows/r2");
  });

  it("keeps the name a real link, for the keyboard and a new tab", async () => {
    open();
    const link = await screen.findByRole("link", { name: "row-0002" });
    expect(link.getAttribute("href")).toBe("/rows/r2");
  });

  it("does not open it from a button of the row, a modified click, or the end of a selection", async () => {
    const { where, idCell } = open();
    await screen.findByText("row-0002");
    fireEvent.click(screen.getByRole("button", { name: "Act r2" }));
    expect(pressed).toHaveBeenCalledWith("r2");
    expect(where()).toBe("/rows");

    fireEvent.click(idCell("r2"), { ctrlKey: true });
    fireEvent.click(idCell("r2"), { metaKey: true });
    fireEvent.click(idCell("r2"), { button: 1 });
    expect(where()).toBe("/rows");

    const text = idCell("r2").firstChild as Text;
    const range = document.createRange();
    range.selectNodeContents(text);
    window.getSelection()?.removeAllRanges();
    window.getSelection()?.addRange(range);
    fireEvent.click(idCell("r2"));
    expect(where()).toBe("/rows");
    window.getSelection()?.removeAllRanges();
    fireEvent.click(idCell("r2"));
    expect(where()).toBe("/rows/r2");
  });
});

// A filter that does not parse leaves the screen with no parameters, the
// key of the whole list: the review saw its cached rows, and their count,
// under "role:control-plane". Under a filter that is not valid the table
// shows no row and tells no count.
describe("VirtualTable under a filter that is not valid", () => {
  function Toggle({ srv, enabled, onLoaded }: { srv: ReturnType<typeof server>; enabled: boolean; onLoaded(n: number): void }) {
    return (
      <VirtualTable<Row>
        label="Rows"
        queryKey={["rows", "name"]}
        fetchPage={srv.page("name")}
        enabled={enabled}
        columns={columns}
        rowKey={(r) => r.id}
        sort="name"
        onSort={() => {}}
        height="900px"
        empty="none"
        onLoaded={onLoaded}
        initialRect={{ width: 1000, height: 900 }}
      />
    );
  }

  it("shows none of the rows it holds, says so, and tells no count", async () => {
    const srv = server();
    const loaded = vi.fn();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const tree = (enabled: boolean) => (
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <Toggle srv={srv} enabled={enabled} onLoaded={loaded} />
        </MemoryRouter>
      </QueryClientProvider>
    );
    const view = render(tree(true));
    const rows = () => view.container.querySelectorAll("tbody tr[data-index]");
    await waitFor(() => expect(rows().length).toBeGreaterThan(0));
    const told = loaded.mock.calls.length;
    view.rerender(tree(false));
    expect(rows()).toHaveLength(0);
    expect(screen.getByText(/the filter is not valid/)).toBeTruthy();
    expect(loaded.mock.calls.length).toBe(told);
    view.unmount();
  });
});

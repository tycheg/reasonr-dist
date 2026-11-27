// The platform's own Tag: it overrides the catalog one in the registry and
// draws a value in the color of its status.
import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { primitives as std } from "@tycheg/reasonr-std-ui";
import own from "virtual:reasonr/primitives";
import type { RR } from "@tycheg/reasonr-runtime";
import Tag from "./Tag";

const rr: RR = { root: { "data-rr": "x" }, submit: {}, open: {}, more: {}, input: () => ({}), result: () => ({}), item: () => ({}) };

describe("taxi Tag", () => {
  it("overrides the standard catalog Tag", () => {
    const registry = { ...std, ...own };
    expect(registry.Tag).toBe(Tag);
    expect(registry.Table).toBe(std.Table);
  });

  it("a status in color", () => {
    const { container } = render(<Tag value="paid" rr={rr} />);
    const tag = container.querySelector("[data-rr=x]")!;
    expect(tag.textContent).toBe("paid");
    expect(tag.className).toContain("green");
  });
});

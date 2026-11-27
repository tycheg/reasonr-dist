// Tag is a platform's own implementation of a catalog primitive: the taxi
// enumeration values in color (the order and driver statuses). It overrides
// the standard catalog's Tag; the model layout does not change.
import { Tag as ATag } from "antd";
import { useLabel } from "@tycheg/reasonr-runtime";
import type { TagProps } from "./reasonr-ui";

const colors: Record<string, string> = {
  searching: "processing", offered: "gold", assigned: "blue", completed: "cyan", paid: "green",
  unpaid: "red", cancelled: "default", noDrivers: "volcano",
  offline: "default", free: "green", busy: "orange",
};

// type is the value type: by it the runtime finds the caption (texts).
export default function Tag({ value, rr, type }: TagProps<string> & { type?: string }) {
  const label = useLabel();
  if (value === null || value === undefined) return null;
  return <ATag {...rr.root} color={colors[value]}>{label(type, value)}</ATag>;
}

import assert from "node:assert/strict";
import { test } from "node:test";
import { itemLabel } from "./label.ts";

test("labels zero, one and several items", () => {
  assert.equal(itemLabel(0), "0 items");
  assert.equal(itemLabel(1), "1 item");
  assert.equal(itemLabel(3), "3 items");
});

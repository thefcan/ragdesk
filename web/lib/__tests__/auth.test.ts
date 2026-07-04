import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { clearToken, getToken, saveToken } from "../auth";

beforeEach(() => localStorage.clear());
afterEach(() => localStorage.clear());

describe("auth token storage", () => {
  it("persists a token under the ragdesk key", () => {
    saveToken("abc123");
    expect(getToken()).toBe("abc123");
    expect(localStorage.getItem("ragdesk_token")).toBe("abc123");
  });

  it("returns null when nothing is stored", () => {
    expect(getToken()).toBeNull();
  });

  it("removes the token on clear", () => {
    saveToken("abc123");
    clearToken();
    expect(getToken()).toBeNull();
    expect(localStorage.getItem("ragdesk_token")).toBeNull();
  });

  it("overwrites an existing token", () => {
    saveToken("first");
    saveToken("second");
    expect(getToken()).toBe("second");
  });
});

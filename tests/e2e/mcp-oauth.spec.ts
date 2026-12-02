// spec: specs/myjournal-e2e.md
// seed: tests/e2e/seed.spec.ts

import { createHash } from "node:crypto";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { test, expect } from "@playwright/test";

const messages = require("../../assets/locales/en.json");

test.describe("Remote MCP OAuth 2.1 authorization", () => {
  test("Client registers, user signs in and approves consent, and MCP tools round-trip", async ({
    page,
    request,
    baseURL,
  }, testInfo) => {
    const fixtureDays: Record<string, string> = {
      chromium: "03",
      firefox: "04",
      webkit: "05",
    };
    const entryDate = `2002-05-${fixtureDays[testInfo.project.name]}`;
    const entryText = `Synthetic MCP e2e entry for ${entryDate}`;
    const resourceURL = `${baseURL}/mcp`;

    let resolveCallback!: (rawURL: string) => void;
    const callbackPromise = new Promise<string>((resolve) => {
      resolveCallback = resolve;
    });
    const callbackServer = createServer((req, res) => {
      resolveCallback(req.url ?? "");
      res.writeHead(200, { "Content-Type": "text/plain" });
      res.end("authorized");
    });
    await new Promise<void>((resolve) => {
      callbackServer.listen(0, "127.0.0.1", () => resolve());
    });

    try {
      const address = callbackServer.address() as AddressInfo;
      const redirectURI = `http://127.0.0.1:${address.port}/cb`;

      // 1. Register a dynamic MCP client via POST /oauth/register.
      const registerRes = await request.post("/oauth/register", {
        data: {
          client_name: "Playwright MCP Client",
          redirect_uris: [redirectURI],
          token_endpoint_auth_method: "none",
        },
      });
      expect(registerRes.status()).toBe(201);
      const { client_id: clientID } = (await registerRes.json()) as {
        client_id: string;
      };
      expect(clientID).toBeTruthy();

      const verifier = "v".repeat(43);
      const challenge = createHash("sha256")
        .update(verifier)
        .digest("base64url");
      const state = "e2e-mcp-state";
      const authorizeParams = new URLSearchParams({
        client_id: clientID,
        redirect_uri: redirectURI,
        response_type: "code",
        code_challenge: challenge,
        code_challenge_method: "S256",
        state,
        resource: resourceURL,
      });

      // 2. Navigate to /oauth/authorize while signed out and verify the local sign-in prompt renders.
      await page.goto(`/oauth/authorize?${authorizeParams.toString()}`);
      await expect(
        page.getByRole("heading", { name: messages["oauthConsent.signInTitle"] }),
      ).toBeVisible();

      // 3. Click the localized local-development sign-in action and verify it returns to /oauth/authorize.
      await page
        .getByRole("link", { name: messages["landing.connectLocal"] })
        .click();
      await expect(page).toHaveURL(/\/oauth\/authorize$/);
      await expect(
        page.getByRole("heading", { name: messages["oauthConsent.title"] }),
      ).toBeVisible();
      await expect(page.getByText("Playwright MCP Client")).toBeVisible();

      // 4. Approve access, capture the loopback callback carrying code/state, exchange tokens, and round-trip /mcp tools.
      await page
        .getByRole("button", { name: messages["oauthConsent.approve"] })
        .click();
      const callbackPath = await callbackPromise;

      const parsedCallback = new URL(callbackPath, redirectURI);
      expect(parsedCallback.searchParams.get("state")).toBe(state);
      const authCode = parsedCallback.searchParams.get("code") ?? "";
      expect(authCode).toBeTruthy();

      const tokenRes = await request.post("/oauth/token", {
        form: {
          grant_type: "authorization_code",
          code: authCode,
          redirect_uri: redirectURI,
          client_id: clientID,
          code_verifier: verifier,
          resource: resourceURL,
        },
      });
      expect(tokenRes.status()).toBe(200);
      const { access_token: accessToken } = (await tokenRes.json()) as {
        access_token: string;
      };
      expect(accessToken).toBeTruthy();

      const headers = {
        Authorization: `Bearer ${accessToken}`,
        Accept: "application/json, text/event-stream",
      };

      const saveRes = await request.post("/mcp", {
        headers,
        data: {
          jsonrpc: "2.0",
          id: 1,
          method: "tools/call",
          params: {
            name: "save_entry",
            arguments: { date: entryDate, text: entryText },
          },
        },
      });
      expect(saveRes.status()).toBe(200);
      const saveBody = (await saveRes.json()) as {
        error?: unknown;
        result?: { isError?: boolean; structuredContent?: { text?: string } };
      };
      expect(saveBody.error).toBeUndefined();
      expect(saveBody.result?.isError).toBeFalsy();
      expect(saveBody.result?.structuredContent?.text).toContain(entryText);

      const getRes = await request.post("/mcp", {
        headers,
        data: {
          jsonrpc: "2.0",
          id: 2,
          method: "tools/call",
          params: {
            name: "get_entry",
            arguments: { date: entryDate, fresh: true },
          },
        },
      });
      expect(getRes.status()).toBe(200);
      const getBody = (await getRes.json()) as {
        error?: unknown;
        result?: { isError?: boolean; structuredContent?: { text?: string } };
      };
      expect(getBody.error).toBeUndefined();
      expect(getBody.result?.isError).toBeFalsy();
      expect(getBody.result?.structuredContent?.text).toContain(entryText);

      const deleteRes = await request.post("/mcp", {
        headers,
        data: {
          jsonrpc: "2.0",
          id: 3,
          method: "tools/call",
          params: {
            name: "delete_entry",
            arguments: { date: entryDate },
          },
        },
      });
      expect(deleteRes.status()).toBe(200);
      const deleteBody = (await deleteRes.json()) as {
        error?: unknown;
        result?: { isError?: boolean; structuredContent?: { deleted?: boolean } };
      };
      expect(deleteBody.error).toBeUndefined();
      expect(deleteBody.result?.isError).toBeFalsy();
      expect(deleteBody.result?.structuredContent?.deleted).toBe(true);
    } finally {
      callbackServer.close();
    }
  });
});

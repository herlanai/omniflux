import { DurableObject } from "cloudflare:workers";

const port = 8080;
const encoder = new TextEncoder();

export default {
  async fetch(request, env) {
    // Fail closed until the demo secret has been provisioned.
    if (!env.DEMO_TOKEN) return new Response("Missing demo secret", { status: 503 });
    const expected = encoder.encode("Bearer " + env.DEMO_TOKEN);
    const supplied = encoder.encode(request.headers.get("Authorization") || "");
    if (expected.length !== supplied.length || !crypto.subtle.timingSafeEqual(expected, supplied)) {
      return new Response("Unauthorized", {
        status: 401, headers: { "WWW-Authenticate": "Bearer" },
      });
    }

    // One stable name keeps this demo on one instance. Never use a user-supplied ID.
    const internal = new Request(request);
    internal.headers.delete("Authorization");
    return env.APP.getByName("demo-v1").fetch(internal);
  },
};

export class OmniFlux extends DurableObject {
  ready;

  async fetch(request) {
    const container = this.ctx.container;
    if (!container.running) this.ready = undefined;
    try {
      // Concurrent cold requests wait for one startup probe sequence.
      this.ready ??= this.start(container);
      const server = await this.ready;
      const url = new URL(request.url);
      url.protocol = "http:";
      url.host = "container";
      url.port = "";
      const forwarded = new Request(url, request);
      forwarded.headers.delete("host");
      // Forward the original body and stream the response, including MCP SSE.
      return await server.fetch(forwarded);
    } catch (error) {
      this.ready = undefined;
      console.error("OmniFlux container unavailable", error);
      return new Response("Service unavailable", { status: 503 });
    }
  }

  async start(container) {
    if (!container.running) {
      container.start({ image: container.images.base, instance: "lite", enableInternet: false });
    }
    await container.setInactivityTimeout(120_000);
    const server = container.getTcpPort(port);
    const deadline = Date.now() + 30_000;
    while (Date.now() < deadline) {
      try {
        const probe = await server.fetch("http://container/readyz", {
          signal: AbortSignal.timeout(1000),
        });
        await probe.body?.cancel();
        if (probe.ok) return server;
      } catch {
        // Only retry readiness checks. A client POST may have side effects.
      }
      await scheduler.wait(200);
    }
    throw new Error("OmniFlux readiness timeout");
  }
}

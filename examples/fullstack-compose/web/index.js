import Fastify from "fastify";

const VERSION = "1.0.0";
const app = Fastify({ logger: true });

app.get("/", async (_req, reply) => {
  const greeting = process.env.GREETING ?? "hello";
  return reply.type("text/plain").send(`${greeting} (compose web ${VERSION})\n`);
});

await app.listen({ port: Number(process.env.PORT) || 3000, host: "0.0.0.0" });

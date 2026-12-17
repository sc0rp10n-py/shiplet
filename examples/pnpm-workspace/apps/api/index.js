import Fastify from "fastify";
import { VERSION, greeting } from "@example/shared";

const app = Fastify({ logger: true });

app.get("/", async (_req, reply) =>
  reply.type("text/plain").send(`${greeting(process.env.GREETING)} (workspace api ${VERSION})\n`),
);

await app.listen({ port: Number(process.env.PORT) || 3000, host: "0.0.0.0" });

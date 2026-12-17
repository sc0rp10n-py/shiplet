import { VERSION } from "../lib/version";

// Read GREETING on every request, not at build time.
export const dynamic = "force-dynamic";

export default function Home() {
  const greeting = process.env.GREETING ?? "hello";
  return (
    <main>
      <h1>{greeting}</h1>
      <p>nextjs-single {VERSION}</p>
    </main>
  );
}

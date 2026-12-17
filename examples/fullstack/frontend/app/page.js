const VERSION = "1.0.0";

export const dynamic = "force-dynamic";

export default function Home() {
  const greeting = process.env.GREETING ?? "hello";
  return (
    <main>
      <h1>{greeting}</h1>
      <p>fullstack frontend {VERSION}</p>
    </main>
  );
}

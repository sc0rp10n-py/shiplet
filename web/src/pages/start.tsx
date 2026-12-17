import { useMutation } from "@tanstack/react-query";
import { useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Logo } from "@/components/Logo";
import { Button, buttonVariants } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, Input } from "@/components/ui/form";
import { Notice } from "@/components/ui/misc";
import { api, ApiError } from "@/lib/api";
import { peopleApi, refreshState } from "@/lib/queries";
import { toast, Toaster } from "@/lib/toast";
import type { State } from "@/lib/types";

export function Start({ state }: { state: State }) {
  return (
    <div className="flex min-h-dvh flex-col items-center bg-muted/30 px-5 py-10 sm:py-20">
      <Logo className="text-lg" />
      <div className="mt-8 w-full max-w-md flex-1">
        {state.phase === "locked" && <Locked />}
        {state.phase === "create_app" && <CreateApp />}
        {state.phase === "install_app" && <InstallApp href={state.installUrl} />}
        {state.phase === "login" && <Login />}
      </div>
      <p className="mt-10 text-xs text-muted-foreground">
        Version {state.version}
        {state.baseDomain && <> on <span className="font-mono">{state.baseDomain}</span></>}
      </p>
      <Toaster />
    </div>
  );
}

function Panel({ title, sub, children, footer }: { title: string; sub: ReactNode; children: ReactNode; footer?: ReactNode }) {
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-xl">{title}</CardTitle>
        <CardDescription>{sub}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">{children}</CardContent>
      {footer && <CardFooter className="gap-2">{footer}</CardFooter>}
    </Card>
  );
}

function Locked() {
  const [code, setCode] = useState("");
  const unlock = useMutation({
    mutationFn: () => api.post("/setup/unlock", { code: code.trim() }),
    meta: { inline: true },
    onSuccess: refreshState,
  });
  const err = unlock.error instanceof ApiError ? (unlock.error.status === 403 ? "That code is not right. Check the output of make up." : unlock.error.message) : unlock.error ? "Could not check the code." : "";
  const submit = (e: FormEvent) => {
    e.preventDefault();
    unlock.mutate();
  };
  return (
    <form onSubmit={submit}>
      <Panel
        title="Enter the setup code"
        sub={<>Shiplet printed a one-time code when it started. Run <code className="rounded-sm bg-muted px-1">make setup-code</code> on the server for a new one.</>}
        footer={<Button type="submit" size="lg" pending={unlock.isPending} disabled={!code.trim()}>Unlock setup</Button>}
      >
        <Field label="Setup code" error={err}>
          {(p) => <Input {...p} value={code} onChange={(e) => setCode(e.target.value)} autoComplete="one-time-code" autoFocus spellCheck={false} className="font-mono" />}
        </Field>
      </Panel>
    </form>
  );
}

function CreateApp() {
  const [org, setOrg] = useState("");
  const form = useRef<HTMLFormElement>(null);
  const [target, setTarget] = useState<{ action: string; manifest: string } | null>(null);
  const build = useMutation({
    mutationFn: () => api.post<{ action: string; manifest: string }>("/setup/manifest", org.trim() ? { organization: org.trim() } : {}),
    meta: { inline: true },
    onSuccess: setTarget,
  });
  // The browser has to send the manifest to GitHub itself, as a normal form post.
  useEffect(() => {
    if (target) form.current?.submit();
  }, [target]);

  return (
    <>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          build.mutate();
        }}
      >
        <Panel
          title="Create a GitHub App for Shiplet"
          sub="It only gets read access to your code, and GitHub sends Shiplet a message on every push."
          footer={<Button type="submit" size="lg" pending={build.isPending || !!target}>Continue to GitHub</Button>}
        >
          <Field label="Organization (optional)" hint="Leave empty to create the app under your own account.">
            {(p) => <Input {...p} value={org} onChange={(e) => setOrg(e.target.value)} placeholder="my-company" autoCapitalize="none" spellCheck={false} />}
          </Field>
          {build.error && <Notice tone="danger">{build.error.message}</Notice>}
        </Panel>
      </form>
      {target && (
        <form ref={form} method="post" action={target.action} className="hidden">
          <input type="hidden" name="manifest" value={target.manifest} />
        </form>
      )}
    </>
  );
}

function InstallApp({ href }: { href?: string }) {
  return (
    <Panel
      title="Choose repositories"
      sub="Pick the repositories Shiplet may read. You can change this later on GitHub."
      footer={
        <>
          <a href={href} className={buttonVariants({ size: "lg" })}>Choose repositories on GitHub</a>
          <Button variant="outline" size="lg" onClick={async () => { await refreshState(); toast("Checked again."); }}>I have done this</Button>
        </>
      }
    >
      <p className="text-sm text-muted-foreground">Come back here when you are done.</p>
    </Panel>
  );
}

function GitHubMark() {
  return (
    <svg viewBox="0 0 16 16" className="size-4" aria-hidden fill="currentColor">
      <path d="M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38 0-.19-.01-.82-.01-1.49-2.01.37-2.53-.49-2.69-.94-.09-.23-.48-.94-.82-1.13-.28-.15-.68-.52-.01-.53.63-.01 1.08.58 1.23.82.72 1.21 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82.64-.18 1.32-.27 2-.27s1.36.09 2 .27c1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48 0 1.07-.01 1.93-.01 2.2 0 .21.15.46.55.38A8.01 8.01 0 0 0 16 8c0-4.42-3.58-8-8-8z" />
    </svg>
  );
}

function Login() {
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const login = useMutation({
    mutationFn: () => peopleApi.login(username.trim(), password),
    meta: { inline: true },
  });
  const err = login.error instanceof ApiError
    ? login.error.status === 401 ? "Wrong username or password." : login.error.message
    : login.error ? "Could not sign in. Try again." : "";
  const submit = (e: FormEvent) => {
    e.preventDefault();
    login.mutate();
  };

  return (
    <Panel title="Sign in" sub="Welcome back." >
      <a href="/auth/login" className={buttonVariants({ variant: "outline", size: "lg" }) + " w-full"}>
        <GitHubMark /> Continue with GitHub
      </a>
      <p className="-mt-2 text-center text-xs text-muted-foreground">For the person who set Shiplet up.</p>
      <div className="flex items-center gap-3 text-xs text-muted-foreground" role="separator" aria-label="or">
        <span className="h-px flex-1 bg-border" />
        or
        <span className="h-px flex-1 bg-border" />
      </div>
      <form onSubmit={submit} className="flex flex-col gap-4">
        <Field label="Username">
          {(p) => <Input {...p} value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="username" autoCapitalize="none" spellCheck={false} />}
        </Field>
        <Field label="Password">
          {(p) => <Input {...p} type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="current-password" />}
        </Field>
        {err && <Notice tone="danger">{err}</Notice>}
        <Button type="submit" size="lg" pending={login.isPending} disabled={!username.trim() || !password}>Sign in</Button>
        <p className="text-center text-xs text-muted-foreground">New here? Ask an admin for an invite link.</p>
      </form>
    </Panel>
  );
}

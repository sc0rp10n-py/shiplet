import { useMutation } from "@tanstack/react-query";
import { useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Logo } from "@/components/Logo";
import { Button, buttonVariants } from "@/components/ui/button";
import { Field, Input } from "@/components/ui/form";
import { Notice } from "@/components/ui/misc";
import { api, ApiError } from "@/lib/api";
import { queryClient } from "@/lib/queries";
import { toast, Toaster } from "@/lib/toast";
import type { State } from "@/lib/types";

const refreshState = () => queryClient.invalidateQueries({ queryKey: ["state"] });

export function Start({ state }: { state: State }) {
  return (
    <div className="mx-auto flex min-h-dvh w-full max-w-md flex-col px-5 py-10 sm:py-20">
      <Logo className="text-lg" />
      <div className="mt-10 flex-1">
        {state.phase === "locked" && <Locked />}
        {state.phase === "create_app" && <CreateApp />}
        {state.phase === "install_app" && <InstallApp href={state.installUrl} />}
        {state.phase === "login" && <Login />}
      </div>
      <p className="mt-10 text-xs text-muted">
        Version {state.version}
        {state.baseDomain && <> on <span className="mono">{state.baseDomain}</span></>}
      </p>
      <Toaster />
    </div>
  );
}

const Heading = ({ children, sub }: { children: ReactNode; sub: ReactNode }) => (
  <>
    <h1 className="text-2xl font-semibold leading-tight">{children}</h1>
    <p className="mt-2 text-[13px] text-muted">{sub}</p>
  </>
);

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
    <form onSubmit={submit} className="flex flex-col gap-4">
      <Heading sub={<>Shiplet printed a one-time code when it started. Run <code className="rounded-sm bg-subtle px-1">make setup-code</code> on the server for a new one.</>}>
        Enter the setup code
      </Heading>
      <Field label="Setup code" error={err}>
        {(p) => <Input {...p} value={code} onChange={(e) => setCode(e.target.value)} autoComplete="one-time-code" autoFocus spellCheck={false} className="mono" />}
      </Field>
      <Button type="submit" variant="primary" size="lg" pending={unlock.isPending} disabled={!code.trim()} className="self-start">
        Unlock setup
      </Button>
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
    <div className="flex flex-col gap-4">
      <Heading sub="It only gets read access to your code, and GitHub sends Shiplet a message on every push.">
        Create a GitHub App for Shiplet
      </Heading>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          build.mutate();
        }}
        className="flex flex-col gap-4"
      >
        <Field label="Organization (optional)" hint="Leave empty to create the app under your own account.">
          {(p) => <Input {...p} value={org} onChange={(e) => setOrg(e.target.value)} placeholder="my-company" autoCapitalize="none" spellCheck={false} />}
        </Field>
        {build.error && <Notice tone="danger">{build.error.message}</Notice>}
        <Button type="submit" variant="primary" size="lg" className="self-start" pending={build.isPending || !!target}>
          Continue to GitHub
        </Button>
      </form>
      {target && (
        <form ref={form} method="post" action={target.action} className="hidden">
          <input type="hidden" name="manifest" value={target.manifest} />
        </form>
      )}
    </div>
  );
}

function InstallApp({ href }: { href?: string }) {
  return (
    <div className="flex flex-col gap-4">
      <Heading sub="Pick the repositories Shiplet may read. You can change this later on GitHub.">Choose repositories</Heading>
      <div className="flex flex-wrap items-center gap-2">
        <a href={href} className={buttonVariants({ variant: "primary", size: "lg" })}>Choose repositories on GitHub</a>
        <Button size="lg" onClick={async () => { await refreshState(); toast("Checked again."); }}>I have done this</Button>
      </div>
    </div>
  );
}

function Login() {
  return (
    <div className="flex flex-col gap-4">
      <Heading sub="Only the GitHub account that finished setup can sign in.">Sign in</Heading>
      <a href="/auth/login" className={buttonVariants({ variant: "primary", size: "lg" }) + " self-start"}>
        Sign in with GitHub
      </a>
    </div>
  );
}

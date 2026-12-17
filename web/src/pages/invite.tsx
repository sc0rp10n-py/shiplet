import { useMutation, useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useState, type FormEvent } from "react";
import { Logo } from "@/components/Logo";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, Input } from "@/components/ui/form";
import { Notice, Skeleton } from "@/components/ui/misc";
import { ApiError } from "@/lib/api";
import { peopleApi } from "@/lib/queries";

const MIN = 12;
const MAX_BYTES = 72;

let captured = "";
/**
 * The token lives after the # so it never reaches server logs. It is read once and removed from the address bar.
 * It is kept in memory because React may render the page twice in development.
 */
function readToken(): string {
  const token = decodeURIComponent(window.location.hash.replace(/^#/, "")).trim();
  if (token) {
    captured = token;
    history.replaceState(null, "", window.location.pathname + window.location.search);
  }
  return captured;
}

const BadLink = () => (
  <Notice tone="danger" title="This invite link does not work">
    It may have expired or already been used. Ask an admin to send you a new link.
  </Notice>
);

export function InvitePage() {
  const [token] = useState(readToken);
  const check = useQuery({
    queryKey: ["invite", token],
    queryFn: () => peopleApi.checkInvite(token),
    enabled: !!token,
    retry: false,
    staleTime: Infinity,
    gcTime: Infinity,
  });

  return (
    <div className="flex flex-col items-center gap-8">
      <Logo className="text-lg" />
      <div className="w-full">
        {!token ? (
          <BadLink />
        ) : check.isPending ? (
          <div role="status" aria-label="Checking your link" className="flex flex-col gap-3">
            <Skeleton className="h-48 w-full" />
          </div>
        ) : check.isError ? (
          check.error instanceof ApiError && check.error.status !== 404 ? (
            <Notice tone="danger" title="Could not check your link" action={<Button variant="outline" size="sm" onClick={() => void check.refetch()}>Try again</Button>}>
              {check.error.message}
            </Notice>
          ) : (
            <BadLink />
          )
        ) : (
          <SetPassword token={token} username={check.data.username} role={check.data.role} />
        )}
      </div>
    </div>
  );
}

function SetPassword({ token, username, role }: { token: string; username: string; role: string }) {
  const navigate = useNavigate();
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [touched, setTouched] = useState(false);

  const accept = useMutation({
    mutationFn: () => peopleApi.acceptInvite(token, password),
    meta: { inline: true },
    onSuccess: () => void navigate({ to: "/" }),
  });

  const tooShort = password.length < MIN;
  const tooLong = new TextEncoder().encode(password).length > MAX_BYTES;
  const mismatch = confirm !== password;
  const local = {
    password: tooShort ? `Use at least ${MIN} characters.` : tooLong ? `Use at most ${MAX_BYTES} bytes.` : "",
    confirm: mismatch ? "The passwords do not match." : "",
  };
  const serverError = accept.error instanceof ApiError ? accept.error : null;
  const serverPw = serverError?.fields.password ?? "";
  const other = accept.error && !serverPw ? (serverError?.status === 404 ? "This link has expired or was already used. Ask an admin for a new one." : accept.error.message) : "";

  const submit = (e: FormEvent) => {
    e.preventDefault();
    setTouched(true);
    if (local.password || local.confirm) return;
    accept.mutate();
  };

  return (
    <form onSubmit={submit} noValidate>
      <Card>
        <CardHeader>
          <CardTitle className="text-xl">Set a password for {username}</CardTitle>
          <CardDescription>
            You are joining Shiplet as {role === "admin" ? "an admin" : role === "owner" ? "the owner" : "a developer"}. Pick a password you do not use anywhere else.
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <Field label="Password" hint={`At least ${MIN} characters.`} error={serverPw || (touched ? local.password : "")}>
            {(p) => <Input {...p} type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="new-password" autoFocus />}
          </Field>
          <Field label="Confirm password" error={touched ? local.confirm : ""}>
            {(p) => <Input {...p} type="password" value={confirm} onChange={(e) => setConfirm(e.target.value)} autoComplete="new-password" />}
          </Field>
          {other && <Notice tone="danger">{other}</Notice>}
        </CardContent>
        <CardFooter>
          <Button type="submit" size="lg" pending={accept.isPending}>Set password and sign in</Button>
        </CardFooter>
      </Card>
    </form>
  );
}

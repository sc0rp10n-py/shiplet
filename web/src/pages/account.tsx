import { useMutation } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, Input } from "@/components/ui/form";
import { Badge, Notice, PageHeader, Skeleton } from "@/components/ui/misc";
import { useMe } from "@/lib/access";
import { ApiError } from "@/lib/api";
import { peopleApi } from "@/lib/queries";
import { toast } from "@/lib/toast";
import { initials } from "@/lib/utils";

const MIN = 12;
const roleText = { owner: "Owner", admin: "Admin", developer: "Developer" } as const;

export function AccountPage() {
  const me = useMe();
  if (!me) return (<><PageHeader title="Account" /><Skeleton className="h-40 w-full max-w-xl" /></>);

  return (
    <>
      <PageHeader title="Account" />
      <div className="flex max-w-xl flex-col gap-4">
        <Card>
          <CardHeader>
            <div className="flex items-center gap-3">
              <Avatar className="size-10">
                {me.avatarUrl && <AvatarImage src={me.avatarUrl} alt="" />}
                <AvatarFallback>{initials(me.login)}</AvatarFallback>
              </Avatar>
              <div className="min-w-0">
                <CardTitle className="truncate">{me.login}</CardTitle>
                <CardDescription className="mt-1 flex flex-wrap items-center gap-2">
                  <Badge tone={me.role === "developer" ? "neutral" : "info"}>{roleText[me.role]}</Badge>
                  <span>{me.kind === "github" ? "Signs in with GitHub" : "Signs in with a password"}</span>
                </CardDescription>
              </div>
            </div>
          </CardHeader>
          <CardContent className="text-sm text-muted-foreground">
            {me.role === "developer" && !me.allProjects ? "You can see the projects an admin gave you access to." : "You can see every project."}
          </CardContent>
        </Card>

        {me.kind === "github" ? (
          <Notice tone="info" title="No password here">
            This account signs in with GitHub, so it has no password in Shiplet. To change how you sign in, change it on GitHub.
          </Notice>
        ) : (
          <PasswordCard />
        )}
      </div>
    </>
  );
}

function PasswordCard() {
  const [current, setCurrent] = useState("");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [touched, setTouched] = useState(false);

  const change = useMutation({
    mutationFn: () => peopleApi.changePassword(current, password),
    meta: { inline: true },
    onSuccess: () => {
      toast("Password changed. Your other sessions were signed out.");
      setCurrent("");
      setPassword("");
      setConfirm("");
      setTouched(false);
    },
  });

  const err = change.error instanceof ApiError ? change.error : null;
  const local = {
    password: password.length < MIN ? `Use at least ${MIN} characters.` : new TextEncoder().encode(password).length > 72 ? "Use at most 72 bytes." : "",
    confirm: confirm !== password ? "The passwords do not match." : "",
  };
  const general = change.error && !err?.fields.current && !err?.fields.password ? (err?.message ?? "Could not change the password.") : "";

  const submit = (e: FormEvent) => {
    e.preventDefault();
    setTouched(true);
    if (!current || local.password || local.confirm) return;
    change.mutate();
  };

  return (
    <form onSubmit={submit} noValidate>
      <Card>
        <CardHeader>
          <CardTitle>Change password</CardTitle>
          <CardDescription>Changing it signs you out everywhere else.</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <Field label="Current password" error={err?.fields.current ?? (touched && !current ? "Enter your current password." : "")}>
            {(p) => <Input {...p} type="password" value={current} onChange={(e) => setCurrent(e.target.value)} autoComplete="current-password" />}
          </Field>
          <Field label="New password" hint={`At least ${MIN} characters.`} error={err?.fields.password ?? (touched ? local.password : "")}>
            {(p) => <Input {...p} type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="new-password" />}
          </Field>
          <Field label="Confirm new password" error={touched ? local.confirm : ""}>
            {(p) => <Input {...p} type="password" value={confirm} onChange={(e) => setConfirm(e.target.value)} autoComplete="new-password" />}
          </Field>
          {general && <Notice tone="danger">{general}</Notice>}
        </CardContent>
        <CardFooter>
          <Button type="submit" pending={change.isPending}>Change password</Button>
        </CardFooter>
      </Card>
    </form>
  );
}

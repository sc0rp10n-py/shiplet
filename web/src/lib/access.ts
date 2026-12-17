import { useQuery } from "@tanstack/react-query";
import { stateQuery } from "@/lib/queries";
import type { StateUser } from "@/lib/types";

/** Owner and admins can do everything. The server still checks every request: this only hides buttons. */
export function isAdmin(user: StateUser | null | undefined): boolean {
  return user?.role === "owner" || user?.role === "admin";
}

/** The signed-in person (from the state query), or undefined while loading or signed out. */
export function useMe(): StateUser | undefined {
  return useQuery(stateQuery).data?.user ?? undefined;
}

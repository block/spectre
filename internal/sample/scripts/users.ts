import { egress, field } from "spectre";
import type { ListUsersResponse, User } from "spectre.sample.v1";
import type { Context } from "spectre.mysql";

field<User, "roles">((roles) => roles.sort());
field<ListUsersResponse, "generatedAt">(() => undefined);

// A revised sample reads users in UTC, which changes none of the JSON it reads.
field<Context, "settings">(({ time_zone, ...settings }) => settings);

interface UserData {
  data: string | null;
}

// A revised sample limits its lookup by ID, which matches at most one user anyway.
egress
  .mysql<UserData>("SELECT data FROM users WHERE id = ? LIMIT ?")
  .replaces<[UserData]>("SELECT data FROM users WHERE id = ?")
  .using(({ values: [id, limit] }, [byID]) => byID(id).slice(0, Number(limit)));

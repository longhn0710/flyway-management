import { execFileSync } from "node:child_process";

// Private bind mounts belong to the caller. Rootless Docker maps that user to
// namespace UID 0. Keep the real host UID with a conventional daemon.
export function fixtureUID() {
  const uid = process.getuid?.();
  if (uid === undefined) throw new Error("Identity fixtures require POSIX");
  const options: string[] = JSON.parse(
    execFileSync("docker", ["info", "--format", "{{json .SecurityOptions}}"], {
      encoding: "utf8",
    }),
  );
  return options.includes("name=rootless") ? 0 : uid;
}

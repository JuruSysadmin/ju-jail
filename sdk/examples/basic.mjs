import { Sandbox } from "../dist/index.js";

const sandbox = await Sandbox.create({ ttlSeconds: 60 });
try {
  await sandbox.writeFile("hello.txt", "Olá do Ju-Jail\n");
  const result = await sandbox.runCommand("/bin/cat", [
    "/run/ju-jail-files/workspace/hello.txt",
  ]);
  process.stdout.write(result.stdout);
  process.stderr.write(result.stderr);
  process.exitCode = result.exitCode;
} finally {
  await sandbox.stop();
}

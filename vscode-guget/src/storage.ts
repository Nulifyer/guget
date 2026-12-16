import { mkdir, readdir, stat, unlink, writeFile } from "fs/promises";
import * as path from "path";

// The windows of one VS Code agree through files in the extension's global
// storage folder.

// Creates folder/name and reports whether this call did. Of several windows
// trying at once, one succeeds. Storage that cannot be written counts as no.
export async function createOnce(folder: string, name: string, content = ""): Promise<boolean> {
  try {
    await mkdir(folder, { recursive: true });
    await writeFile(path.join(folder, name), content, { flag: "wx" });
    return true;
  } catch {
    return false;
  }
}

// Removes the files in folder that start with prefix and are older than age.
export async function removeOlder(folder: string, prefix: string, age: number, now = Date.now()): Promise<void> {
  for (const name of await readdir(folder).catch((): string[] => [])) {
    const file = path.join(folder, name);
    if (name.startsWith(prefix) && now - await stat(file).then(info => info.mtimeMs, () => now) > age) {
      await unlink(file).catch(() => undefined);
    }
  }
}

// Reads TypeScript files and stops at the first one that is not valid. It does not check types.
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

process.removeAllListeners('warning'); // the function is new in node
for (const file of process.argv.slice(2)) {
  const text = readFileSync(file, 'utf8');
  if (text.includes('\0') || /^\uFEFF?\s*</.test(text)) continue; // a video or a translation of Qt has the same ending
  try {
    stripTypeScriptTypes(text);
  } catch (e) {
    if (e.code === 'ERR_UNSUPPORTED_TYPESCRIPT_SYNTAX') continue; // valid, but node cannot run it, such as an enum
    console.error(`${file}: ${e.message}`);
    process.exit(1);
  }
}

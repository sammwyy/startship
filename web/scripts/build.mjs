import { build } from "vite";
import { withBranding } from "./branding.mjs";

await withBranding((publicDir) => build({ publicDir }));

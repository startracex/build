import nodeFS from "./node-fs.js";
import { createRuntime } from "./runtime.js";
import type {
  BuildOptions,
  BuildResult,
  MinifyResult,
  MinifySettings,
  SourceMap,
  TransformResult,
} from "./types.js";

export type {
  BuildOptions,
  BuildResult,
  FSAdapter,
  File,
  Format,
  MinifyResult,
  MinifySettings,
  Mode,
  OutputOptions,
  Plugin,
  SourceMap,
  TransformResult,
} from "./types.js";

// Normalize once here so the Go side never has to know about host specifics.
function normalizeOptions(options: BuildOptions) {
  const plugins = options.plugins?.map((plugin) => {
    const transform = plugin.transform;
    return {
      ...plugin,
      transform: transform
        ? (code: string, id: string) => {
            const result = transform(code, id);
            if (!result || typeof result.map !== "object" || result.map === null) {
              return result;
            }
            return { ...result, map: JSON.stringify(result.map) };
          }
        : undefined,
    };
  });
  const isPage = (entry: string) => /\.html?$/i.test(entry);
  const mode =
    options.mode ??
    (options.entries?.some(isPage) ||
    (options.entries?.length === 1 && options.outputs?.some((out) => out.outFile))
      ? "app"
      : "lib");
  return {
    ...options,
    mode,
    plugins,
    fs: options.fs ?? nodeFS,
    cwd: options.cwd ?? process.cwd(),
  };
}

function parseMap(text: string | undefined): SourceMap | null {
  return text ? (JSON.parse(text) as SourceMap) : null;
}

/** Bundles with the wasm build and returns emitted files without writing them. */
export async function build(options: BuildOptions = {}): Promise<BuildResult> {
  const runtime = await createRuntime();
  const result = runtime.build(normalizeOptions(options));
  if ("error" in result) {
    throw new Error(result.error);
  }
  return result;
}

/** Transpiles one source file without writing it. */
export async function transform(
  fileName: string,
  code: string,
  compilerOptions?: any,
): Promise<TransformResult> {
  const runtime = await createRuntime();
  const result = runtime.transform(
    fileName,
    code,
    compilerOptions === undefined ? undefined : JSON.stringify(compilerOptions),
  );
  if ("error" in result) {
    throw new Error(result.error);
  }
  return {
    code: result.code,
    map: parseMap(result.map),
    declaration: result.declaration ?? "",
    declarationMap: parseMap(result.declarationMap),
  };
}

/** Minifies one JavaScript source and returns its map back to the input. */
export async function minify(
  fileName: string,
  code = "",
  options?: MinifySettings,
): Promise<MinifyResult> {
  const runtime = await createRuntime();
  const result = runtime.minify(fileName, code, options);
  if ("error" in result) {
    throw new Error(result.error);
  }
  return { code: result.code, map: parseMap(result.map) };
}

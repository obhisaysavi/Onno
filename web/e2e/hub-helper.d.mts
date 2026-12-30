export interface HubInstance {
  url: string;
  mintOpenURL: () => string;
  stop: () => Promise<void>;
}

export function prepareTestEnv(): { tempRootDir: string; binPath: string };
export function cleanupDir(dir: string): void;
export function writeFileInDir(dir: string, name: string, content: string): string;
export function screenshotPath(name: string): string;
export function t10ScreenshotPath(name: string): string;
export function t11ScreenshotPath(name: string): string;
export function startHub(binPath: string, tempRootDir: string): Promise<HubInstance>;
export function apiUploadText(
  hubUrl: string,
  bearerToken: string,
  filePath: string,
  content: string,
  expectedRevision?: number,
): Promise<{ entry_id: string; revision: number; path_nfc: string }>;
export function apiDeleteFile(hubUrl: string, bearerToken: string, filePath: string): Promise<void>;

import {
  test,
  expect,
  chromium,
  type BrowserContext,
  type Download,
  type Page,
} from "@playwright/test";
import { execFileSync } from "node:child_process";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { digest, partSize, transferFixture } from "./web-transfer-fixture";

type Fixture = Awaited<ReturnType<typeof transferFixture>>;
test.setTimeout(90_000);
test.skip(
  process.env.OXICLOUD_WEB_TRANSFER_FIXTURE !== "1",
  "Runs against the dedicated loopback transfer fixture",
);

async function open(profile: string) {
  return chromium.launchPersistentContext(profile, {
    channel: process.env.W1_CHROMIUM_CHANNEL,
    locale: process.env.W1_BROWSER_LOCALE,
    headless: true,
    acceptDownloads: true,
  });
}

async function login(page: Page, fixture: Fixture, username = "alice") {
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("console", (event) => {
    if (event.type() === "error") errors.push(event.text());
  });
  const response = await page.request.post(fixture.origin + "/api/auth/login", {
    data: { username, password: "fixture-password" },
  });
  expect(response.status()).toBe(200);
  await page.goto(fixture.origin + "/files");
  try {
    await expect(page).toHaveURL(/\/files(?:\/.*)?$/);
    await expect(page.getByTestId("files-add-btn")).toBeVisible();
  } catch (error) {
    throw new Error(
      JSON.stringify({
        errors,
        fixture: fixture.failures,
        requests: fixture.requested.filter((request) =>
          request.includes("/api/"),
        ),
      }),
      { cause: error },
    );
  }
}

const choose = (page: Page, name: string, buffer: Buffer) =>
  page
    .getByTestId("files-upload-file-input")
    .setInputFiles({ name, mimeType: "application/octet-stream", buffer });

test("resumes after fixture restart and profile reopen using only missing parts and the original digest", async ({}, info) => {
  await mkdir(info.outputDir, { recursive: true });
  const fixture = await transferFixture(info.outputPath("fixture.bin"));
  const profile = info.outputPath("profile");
  const name = "原件.bin";
  const original = Buffer.alloc(9 * 1024 * 1024, 0x61);
  const wrong = Buffer.from(original);
  wrong[wrong.length - 1] = 0x62;
  expect(wrong.length).toBe(original.length);
  let context: BrowserContext | undefined;
  try {
    context = await open(profile);
    let page = context.pages()[0];
    await login(page, fixture);
    await expect(page.getByTestId("empty-state")).toBeVisible();
    fixture.blockParts(1);
    await choose(page, name, original);
    await expect(page.getByTestId("files-web-upload-resume")).toBeVisible({
      timeout: 20_000,
    });
    const task = fixture.uploads()[0];
    expect(task.parts.size).toBe(1);
    expect(task.sha256).toBe(digest(original));
    await context.close();
    await fixture.restart();
    fixture.blockParts();
    fixture.losePart(1);
    fixture.loseCommit();

    context = await open(profile);
    page = context.pages()[0];
    // Restart both the browser profile and the loopback fixture. The fixture
    // session cookie is intentionally session-only, so log in again.
    await login(page, fixture);
    const resume = page.getByTestId("files-web-upload-resume");
    await expect(resume).toBeVisible();
    await expect(
      page.getByText(partSize + " of " + original.length + " bytes confirmed"),
    ).toBeVisible();
    const other = await context.newPage();
    await other.goto(fixture.origin + "/files");
    await expect(other.getByTestId("files-web-upload-resume")).toBeVisible();
    const attemptsBefore = fixture.attempts.length;
    await other.getByTestId("files-web-upload-resume").setInputFiles({
      name,
      mimeType: "application/octet-stream",
      buffer: wrong,
    });
    await expect(
      other
        .getByRole("status")
        .filter({ hasText: "differs from the original" }),
    ).toBeVisible();
    expect(fixture.attempts).toHaveLength(attemptsBefore);

    await Promise.all([
      resume.setInputFiles({
        name,
        mimeType: "application/octet-stream",
        buffer: original,
      }),
      other.getByTestId("files-web-upload-resume").setInputFiles({
        name,
        mimeType: "application/octet-stream",
        buffer: original,
      }),
    ]);
    await expect
      .poll(() => fixture.clock.get(task.id), { timeout: 20_000 })
      .toBe(1);
    await expect.poll(() => fixture.names()).toEqual([name]);
    await page.reload();
    await expect(page.getByTestId(name)).toBeVisible();
    expect(fixture.attempts.slice(attemptsBefore)).toEqual([
      { task: task.id, index: 1 },
    ]);

    await page.getByTestId(name).click({ button: "right" });
    const fileDownload = page.waitForEvent("download");
    await page.getByTestId("files-ctx-download-item").click();
    const downloaded = await fileDownload;
    expect(downloaded.suggestedFilename()).toBe(name);
    const output = info.outputPath("downloaded-original.bin");
    await downloaded.saveAs(output);
    const actual = digest(await readFile(output));
    expect(actual).toBe(digest(original));
    await writeFile(
      info.outputPath("original-sha256.json"),
      JSON.stringify(
        {
          name,
          size: original.length,
          sha256: actual,
          attempts: fixture.attempts,
          published: [...fixture.clock],
          observed: fixture.requested,
        },
        null,
        2,
      ),
    );
    expect(fixture.failures).toEqual([]);
  } finally {
    await writeFile(
      info.outputPath("fixture-observed.json"),
      JSON.stringify(
        {
          origin: fixture.origin,
          browser: context?.browser()?.version(),
          attempts: fixture.attempts,
          failures: fixture.failures,
          requests: fixture.requested.filter((path) => path.includes("/api/")),
          pages: await Promise.all(
            (context?.pages() ?? []).map((page) =>
              page
                .locator("main")
                .innerText({ timeout: 1000 })
                .catch(() => ""),
            ),
          ),
        },
        null,
        2,
      ),
    );
    await context?.close();
    await fixture.close();
  }
});

test("uses one native archive flow for folders and selections and displays failed preparation", async ({}, info) => {
  await mkdir(info.outputDir, { recursive: true });
  const fixture = await transferFixture(info.outputPath("fixture.bin"));
  const context = await open(info.outputPath("profile"));
  const name = "中文.txt";
  const folderName = "folder-input";
  const bytes = Buffer.from("原始 bytes\n");
  const directory = info.outputPath(folderName);
  const empty = Buffer.alloc(0);
  const archiveDigests: unknown[] = [];
  try {
    const page = context.pages()[0];
    await login(page, fixture);
    await expect(page.getByTestId("empty-state")).toBeVisible();
    await mkdir(join(directory, "nested"), { recursive: true });
    await writeFile(join(directory, "nested", name), bytes);
    await writeFile(join(directory, "empty.txt"), empty);
    await page
      .getByTestId("files-upload-folder-input")
      .setInputFiles(directory);
    await expect(page.getByTestId(folderName)).toBeVisible({ timeout: 20_000 });
    await expect
      .poll(() => fixture.names().sort())
      .toEqual(["empty.txt", name]);
    const dropped = await page.evaluateHandle(() => {
      const drop = new DataTransfer();
      drop.items.add(
        new File(["via drop"], "dropped.txt", { type: "text/plain" }),
      );
      return drop;
    });
    await page.locator("body").dispatchEvent("drop", { dataTransfer: dropped });
    await dropped.dispose();
    await expect(page.getByTestId("dropped.txt")).toBeVisible();
    const expected = {
      [folderName + "/empty.txt"]: digest(empty),
      [folderName + "/nested/" + name]: digest(bytes),
    };

    async function checkZip(
      downloadPromise: Promise<Download>,
      label: string,
      hashes: Record<string, string>,
    ) {
      const download = await downloadPromise;
      const zip = info.outputPath(label + ".zip");
      await download.saveAs(zip);
      const actual = JSON.parse(
        execFileSync(
          "python",
          [
            "-c",
            [
              "import hashlib,json,sys,zipfile",
              "with zipfile.ZipFile(sys.argv[1]) as z:",
              " print(json.dumps({n:hashlib.sha256(z.read(n)).hexdigest() for n in z.namelist()}))",
            ].join("\n"),
            zip,
          ],
          { encoding: "utf8" },
        ),
      );
      expect(actual).toEqual(hashes);
      archiveDigests.push({
        label,
        filename: download.suggestedFilename(),
        sha256: digest(await readFile(zip)),
        entries: actual,
      });
    }

    await page.getByTestId(folderName).click({ button: "right" });
    const folderArchive = page.waitForEvent("download", { timeout: 15_000 });
    await page.getByTestId("files-ctx-download-zip-item").click();
    await checkZip(folderArchive, "folder", expected);

    await page.getByTestId("display-mode-view-toggle-btn").click();
    await page.getByTestId("resource-list-select-all-checkbox").check();
    const selectionArchive = page.waitForEvent("download", { timeout: 15_000 });
    await page.getByTestId("files-batch-download-btn").click();
    await checkZip(selectionArchive, "selection", {
      ...expected,
      "dropped.txt": digest(Buffer.from("via drop")),
    });

    fixture.failArchive();
    await page.getByTestId(folderName).click({ button: "right" });
    await page.getByTestId("files-ctx-download-zip-item").click();
    await expect(
      page
        .getByText(
          "An original could not be read. No archive was made available.",
        )
        .filter({ visible: true })
        .first(),
    ).toBeVisible();
    expect(
      fixture.requested.filter((path) =>
        /^GET \/api\/web\/archives\/.*\/content$/.test(path),
      ),
    ).toHaveLength(2);
    await writeFile(
      info.outputPath("archive-sha256.json"),
      JSON.stringify(archiveDigests, null, 2),
    );
    expect(fixture.failures).toEqual([]);
  } finally {
    await context.close();
    await fixture.close();
  }
});

test("honors skip, keep both, stale replace, cancellation, and expiry", async ({}, info) => {
  await mkdir(info.outputDir, { recursive: true });
  const fixture = await transferFixture(info.outputPath("fixture.bin"));
  const context = await open(info.outputPath("profile"));
  try {
    const page = context.pages()[0];
    await login(page, fixture);
    await expect(page.getByTestId("empty-state")).toBeVisible();
    await choose(page, "conflict.txt", Buffer.from("first"));
    await expect(page.getByTestId("conflict.txt")).toBeVisible();
    const uploadCount = fixture.uploads().length;
    const selectConflict = async () => {
      await choose(page, "conflict.txt", Buffer.from("other"));
      await expect(page.getByTestId("upload-conflict-dialog")).toBeVisible();
    };
    const submit = () => page.getByTestId("upload-conflict-confirm").click();
    await selectConflict();
    await submit();
    await expect(page.getByTestId("upload-conflict-dialog")).toHaveCount(0);
    expect(fixture.uploads()).toHaveLength(uploadCount);

    await selectConflict();
    await page.getByTestId("upload-conflict-bulk-keep-both").click();
    await submit();
    await expect(page.getByTestId("conflict (2).txt")).toBeVisible();
    fixture.staleReplace(true);
    await selectConflict();
    await page.getByTestId("upload-conflict-bulk-replace").click();
    await submit();
    await expect(
      page.getByText(
        "The destination changed. Select the file again to review conflicts.",
      ),
    ).toBeVisible();

    fixture.blockParts(0);
    await choose(page, "cancel-me", Buffer.from("test cancellation"));
    const cancelled = page
      .getByTestId("files-web-upload-task")
      .filter({ hasText: "cancel-me" });
    await expect
      .poll(
        () =>
          fixture.uploads().find((task) => task.name === "cancel-me")?.state,
      )
      .toBe("uploading");
    await cancelled.getByTestId("files-web-upload-cancel").click();
    await expect(cancelled).toHaveCount(0);
    expect(
      fixture.uploads().find((task) => task.name === "cancel-me")?.state,
    ).toBe("cancelled");

    await choose(page, "expire-me", Buffer.from("test expiration"));
    await expect(page.getByTestId("files-web-upload-resume")).toBeVisible({
      timeout: 20_000,
    });
    const expired = fixture.uploads().find((task) => task.name === "expire-me");
    expect(expired).toBeDefined();
    fixture.expire(expired!.id);
    await page.reload();
    await expect(
      page.getByText("Upload expired. Start a new upload."),
    ).toBeVisible();
    await expect(page.getByTestId("files-web-upload-resume")).toHaveCount(0);

    await choose(page, "alice-only", Buffer.from("account switch"));
    await expect(page.getByTestId("files-web-upload-resume")).toBeVisible({
      timeout: 20_000,
    });
    await context.clearCookies();
    await login(page, fixture, "bob");
    await expect(page.getByTestId("files-web-upload-resume")).toHaveCount(0);
    expect(fixture.failures).toEqual([]);
  } finally {
    await context.close();
    await fixture.close();
  }
});

test("disables transfer controls when the server advertises a disabled capability", async ({}, info) => {
  await mkdir(info.outputDir, { recursive: true });
  const fixture = await transferFixture(
    info.outputPath("fixture.bin"),
    "disabled",
  );
  const context = await open(info.outputPath("profile"));
  try {
    const page = context.pages()[0];
    await login(page, fixture);
    await expect(page.getByTestId("files-upload-file-input")).toBeDisabled();
    await expect(page.getByTestId("files-upload-folder-input")).toBeDisabled();
    await expect(page.getByTestId("files-web-upload-resume")).toHaveCount(0);
    expect(fixture.requested.some((path) => path.includes("/api/web/"))).toBe(
      false,
    );
    expect(fixture.failures).toEqual([]);
  } finally {
    await context.close();
    await fixture.close();
  }
});

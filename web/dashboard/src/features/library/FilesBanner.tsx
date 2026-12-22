import { HardDrive } from "lucide-react";
import { useNavigate } from "react-router";
import { useFilesAccess } from "../../data/client";
import { Button } from "../../ui/primitives";

/** Shown on every page while the owner's phone can reach this computer's
 *  files (D-FILES1). */
export function FilesBanner() {
  const { data } = useFilesAccess();
  const navigate = useNavigate();
  if (!data || data.mode === "off") return null;
  return (
    <div role="status" className="flex shrink-0 items-center gap-3 border-b border-warning/40 bg-warning/[0.10] px-4 py-1.5 text-[13px]">
      <HardDrive className="h-4 w-4 shrink-0 text-warning" aria-hidden />
      <p className="min-w-0 flex-1">
        <span className="font-semibold text-warning">PC files are open</span> to your paired phone ({data.mode === "write" ? "read and write" : "read only"}).
      </p>
      <Button size="sm" variant="ghost" onClick={() => navigate("/files")}>
        Manage
      </Button>
    </div>
  );
}

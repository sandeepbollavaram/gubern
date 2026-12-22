/** How an automation starts, in words (Automations page). */
export function scheduleText(g: { interval_minutes?: number; cron?: string; trigger?: string; watch?: string }): string {
  if (g.trigger === "webhook") return "when its webhook is called";
  if (g.trigger === "file") return `when files in ${g.watch || "its workspace"} change`;
  if (g.trigger === "git") return `when ${(g.watch ?? "").replace(/^git:/, "") || "its branch"} gets a new commit`;
  if (g.cron) return `on schedule ${g.cron}`;
  return every(g.interval_minutes);
}

// Plain-language interval of an L4 schedule (Automations page).
export function every(minutes?: number): string {
  if (!minutes || minutes <= 0) return "on a schedule";
  const day = 24 * 60;
  if (minutes % day === 0) return minutes === day ? "every day" : `every ${minutes / day} days`;
  if (minutes % 60 === 0) return minutes === 60 ? "every hour" : `every ${minutes / 60} hours`;
  return `every ${minutes} minutes`;
}

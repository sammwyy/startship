import { useMutation } from "@tanstack/react-query";
import { request } from "../services/api";

export function useGitHubManifest() {
  return useMutation({
    mutationFn: async (options: {
      workspace_id?: string;
      organization?: string;
    }) => {
      const { url, manifest } = await request<{
        url: string;
        manifest: Record<string, unknown>;
      }>("system/github-app/manifest", options);
      const form = document.createElement("form");
      form.hidden = true;
      form.method = "POST";
      form.action = url;
      const input = document.createElement("input");
      input.type = "hidden";
      input.name = "manifest";
      input.value = JSON.stringify(manifest);
      form.append(input);
      document.body.append(form);
      try {
        form.submit();
      } finally {
        form.remove();
      }
    },
  });
}

# Check the release gates on pull requests, without creating tags or releases.
require "yaml"
require "json"

release = YAML.safe_load(File.read(".github/workflows/release.yml")).fetch("jobs")
checks = YAML.safe_load(File.read(".github/workflows/check.yml")).fetch("jobs")
verify = release.fetch("verify").fetch("steps").map { |step| step["run"] }.compact.join("\n")
abort "Check the version and main tip before building" unless
  verify.include?("git fetch --no-tags origin +refs/heads/main:refs/remotes/origin/main") &&
  verify.include?('[[ "$GITHUB_REF_NAME" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]') &&
  verify.include?('[[ "$(git rev-parse HEAD)" == "$(git rev-parse refs/remotes/origin/main)" ]]') &&
  verify.include?("git merge-base --is-ancestor HEAD refs/remotes/origin/main")

abort "Require the complete check workflow before publishing" unless
  release.dig("checks", "needs") == "verify" &&
  release.dig("checks", "uses") == "./.github/workflows/check.yml" &&
  release.dig("release", "needs") == "checks" &&
  checks.dig("compare", "needs") == "check"

policy = JSON.parse(File.read(".github/rulesets/tag-protection.json"))
abort "Protect release tags" unless
  policy["target"] == "tag" && policy["enforcement"] == "active" &&
  policy.dig("conditions", "ref_name", "include") == ["refs/tags/v*"] &&
  policy.fetch("rules").map { |rule| rule["type"] }.sort == %w[creation deletion non_fast_forward update]

abort "Allow only the release identity to bypass tag protection" unless
  policy.fetch("bypass_actors") == [
    { "actor_id" => 1017848, "actor_type" => "User", "bypass_mode" => "always" }
  ]

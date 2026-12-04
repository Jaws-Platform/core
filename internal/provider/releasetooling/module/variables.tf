variable "tooling_account" {
  type = string
  validation {
    condition     = can(regex("^[0-9]{12}$", var.tooling_account))
    error_message = "Select the registered twelve-digit tooling account."
  }
}

variable "region" {
  type = string
  validation {
    condition     = can(regex("^(us|eu|ap|sa|ca|me|af|il|mx)-[a-z0-9]+-[0-9]+$", var.region))
    error_message = "Select a commercial AWS region."
  }
}

variable "subnet_ids" {
  type = set(string)
  validation {
    condition     = length(var.subnet_ids) > 0 && length(var.subnet_ids) <= 16
    error_message = "Supply between one and sixteen existing subnets for the Beacon task."
  }
}

variable "security_group_ids" {
  type = set(string)
  validation {
    condition     = length(var.security_group_ids) > 0 && length(var.security_group_ids) <= 5
    error_message = "Supply between one and five existing security groups for the Beacon task."
  }
}

variable "cluster_name" { type = string }
variable "service_name" { type = string }
variable "table_name" { type = string }
variable "task_execution_role_name" { type = string }
variable "beacon_role_name" { type = string }

variable "beacon_image" {
  description = "Linux x86_64 Beacon image in ECR Public or private ECR, pinned by digest."
  type        = string
  validation {
    condition = (
      can(regex("^[0-9]{12}\\.dkr\\.ecr\\.(us|eu|ap|sa|ca|me|af|il|mx)-[a-z0-9]+-[0-9]+\\.amazonaws\\.com/[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*(/[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*)*@sha256:[0-9a-f]{64}$", var.beacon_image)) ||
      (
        can(regex("^public\\.ecr\\.aws/[a-z][a-z0-9]+([._-][a-z0-9]+)*/([a-z0-9]+([._-][a-z0-9]+)*/)*[a-z0-9]+([._-][a-z0-9]+)*@sha256:[0-9a-f]{64}$", var.beacon_image)) &&
        can(regex("^public\\.ecr\\.aws/[^/]{2,50}/[^@]{2,205}@", var.beacon_image)) &&
        can(regex("^[^@]{1,255}@", var.beacon_image))
      )
    )
    error_message = "Use an ECR Public (public.ecr.aws/alias/repository) or private ECR image URI pinned by sha256 digest for Beacon."
  }
}

variable "worker_image" {
  description = "Linux x86_64 Lambda worker image in private ECR in the function region, pinned by digest."
  type        = string
  validation {
    condition     = can(regex("^[0-9]{12}\\.dkr\\.ecr\\.(us|eu|ap|sa|ca|me|af|il|mx)-[a-z0-9]+-[0-9]+\\.amazonaws\\.com/[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*(/[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*)*@sha256:[0-9a-f]{64}$", var.worker_image))
    error_message = "Use a private ECR repository URI and immutable sha256 digest for the worker."
  }
}

variable "projects" {
  description = "Exact release project labels and owner-selected names for their worker functions and roles."
  type = map(object({
    function_name = string
    role_name     = string
  }))
  validation {
    condition     = length(var.projects) > 0 && length(distinct([for p in var.projects : p.function_name])) == length(var.projects)
    error_message = "Supply at least one release project and a distinct worker function name for each."
  }
  validation {
    condition     = alltrue([for name in keys(var.projects) : can(regex("^[A-Za-z0-9][A-Za-z0-9._-]*$", name)) && length(name) <= 2048])
    error_message = "Each project label must be a contract-valid name within the DynamoDB partition key limit of 2048 bytes."
  }
}

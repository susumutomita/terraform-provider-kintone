terraform {
  required_providers {
    kintone = {
      source = "susumutomita/kintone"
    }
  }
}

# Set KINTONE_BASE_URL, KINTONE_USERNAME and KINTONE_PASSWORD outside HCL.
provider "kintone" {}

variable "operator_login" {
  type = string
}

variable "template_id" {
  type = string
}

resource "kintone_space" "fixture" {
  template_id = var.template_id
  name        = "Disposable fixture space"
  # Explicitly opt in only for a newly created disposable space.
  delete_on_destroy = true
  members = [{
    entity_type = "USER"
    entity_code = var.operator_login
    is_admin    = true
    include_subs = false
  }]
}

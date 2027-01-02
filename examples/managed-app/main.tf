terraform {
 required_providers {
  kintone = { source = "susumutomita/kintone" }
 }
}
# KINTONE_BASE_URL, KINTONE_USERNAME, KINTONE_PASSWORD environment variables.
provider "kintone" {}
variable "template_id" { type = string }
variable "operator_login" { type = string }
resource "kintone_space" "fixture" {
 template_id = var.template_id
 name = "Fixture space"
 app_name = "Fixture app"
 delete_on_destroy = true # only a dedicated, newly created disposable space
 members = [{
  entity_type = "USER"
  entity_code = var.operator_login
  is_admin = true
  include_subs = false
 }]
}
resource "kintone_app" "fixture" {
 name = "Fixture app"
 description = "Synthetic"
 restore_after_play = true # dedicated synthetic roster only
 managed_app_json = kintone_space.fixture.app_reference_json
 rights = [{
  entity_type = "USER"
  entity_code = var.operator_login
  include_subs = false
  app_editable = true
  record_viewable = true
  record_addable = true
  record_editable = true
  record_deletable = true
  record_importable = false
  record_exportable = false
 }]
 managed_fields_json = jsonencode([
  {type="SINGLE_LINE_TEXT",code="title",label="Title",required=true,unique=true},
  {type="DROP_DOWN",code="category",label="Category",options=["one","two"]},
  {type="CHECK_BOX",code="tags",label="Tags",options=["a","b"]}
 ])
 managed_records_json = jsonencode([{title={value="sample"},category={value="one"},tags={value=["a"]}}])
 desktop_js_json = jsonencode([{name="panel.js",content=file("${path.module}/panel.js")}]) # needs a kintone administrator
 record_rights_json = jsonencode([{filterCond="category in (\"one\")",entities=[{entity={type="USER",code=var.operator_login},viewable=true,editable=true,deletable=true}]}, {filterCond="",entities=[{entity={type="USER",code=var.operator_login},viewable=true,editable=true,deletable=true}]}])
 field_rights_json = jsonencode([{code="title",entities=[{entity={type="USER",code=var.operator_login},accessibility="WRITE"}]}])
 pending_acl_json = jsonencode({kind="record",rights=[{filterCond="category in (\"two\")",entities=[{entity={type="USER",code=var.operator_login},viewable=true}]}]})
}

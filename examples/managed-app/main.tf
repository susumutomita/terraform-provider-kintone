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
 delete_on_destroy = false # enable only after verifying the entire dedicated space is disposable
 members = [{
  entity_type = "USER"
  entity_code = var.operator_login
  is_admin = true
  include_subs = false
 }]
}
resource "kintone_app" "fixture" {
 name = "Fixture app"
 managed_space_json = jsonencode({
  origin = kintone_space.fixture.origin
  id = kintone_space.fixture.id
  thread_id = kintone_space.fixture.default_thread_id
  creator = kintone_space.fixture.creator
  created_by_provider = kintone_space.fixture.created_by_provider
 })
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
 record_rights_json = jsonencode([{filterCond="category = \"one\"",entities=[{entity={type="USER",code=var.operator_login},viewable=true,editable=true}]}])
 field_rights_json = jsonencode([{code="title",entities=[{entity={type="USER",code=var.operator_login},accessibility="WRITE"}]}])
 pending_acl_json = jsonencode({kind="record",rights=[{filterCond="category = \"two\"",entities=[{entity={type="USER",code=var.operator_login},viewable=true}]}]})
}

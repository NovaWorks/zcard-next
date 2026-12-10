import { api } from './client';
import { getOrderAccessToken, rememberOrderAccessToken } from './index';
export interface SocialField {
 key:string;label:string;type:'text'|'url'|'username'|'integer'|'lines'|'date'|'enum';required:boolean;
 min?:number;max?:number;max_length?:number;min_items?:number;max_items?:number;options?:string[];placeholder?:string;disallow_blank_lines?:boolean;
}
export interface SocialSchema {
 version:number;revision:string;profile:string;fields:SocialField[];
 quantity:{mode:'explicit'|'derived_lines'|'absent'|'range_per_event';field?:string;lines_field?:string;line_policy?:'all'|'nonempty';min?:number;max?:number;step?:number;step_base?:number;min_field?:string;max_field?:string};
 billing:{mode:string;currency:string;verified:boolean;runs_multiplier_verified?:boolean};cancel:boolean;refill:boolean;purchasable:boolean;unavailable_reason?:string;
}
export interface SocialQuote {quote_id:string;amount_cents:number;calculated_amount?:string;payable_amount?:string;currency:string;expires_at:number;quantity?:number}
export interface SocialOrder {
 state:string;phase:string;snapshot?:{version?:string|number;quantity?:number;start_count?:number;remains?:number;completed_quantity?:number;settlement_state?:string};
 paid_amount?:string;refunded_amount?:string;paid_amount_cents:number;refunded_amount_cents:number;refund_status:string;can_cancel:boolean;can_refill:boolean;active:boolean;message?:string;
 operation_status?:string;operation_action?:string;operation_request_id?:string;
}
const productPath=(id:number|string,pageSlug?:string)=>`${pageSlug?'/social-pages/'+encodeURIComponent(pageSlug):''}/products/${encodeURIComponent(String(id))}/social`;
export async function socialSchema(id:number|string,pageSlug?:string) {
 const result = await api.get<SocialSchema>(productPath(id,pageSlug)+'/schema');
 const schema = result.data;
 if (!schema || schema.billing?.runs_multiplier_verified || !Array.isArray(schema.fields)) return result;
 const scheduled = (field:SocialField) => field.key === 'runs' || field.key === 'interval';
 const requiresSchedule = schema.fields.some(field => scheduled(field) && field.required);
 return { ...result, data: {
   ...schema,
   fields: schema.fields.filter(field => !scheduled(field)),
   purchasable: schema.purchasable && !requiresSchedule,
   unavailable_reason: requiresSchedule ? '分批投放计费尚未确认' : schema.unavailable_reason,
 } };
}
export const socialQuote=(id:number|string,schema_revision:string,parameters:Record<string,string>,pageSlug?:string)=>api.post<SocialQuote>(productPath(id,pageSlug)+'/quotes',{schema_revision,parameters,settlement_precision:5});
export async function buySocial(id:number|string,quote_id:string,request_id:string,pageSlug?:string,extra?:{quote_ids?:string[];guest_contact?:string;captcha_id?:string;captcha_code?:string}) {
 const result = await api.post<{order_no:string;total_cents:number;total_amount?:string;order_access_token?:string}>(productPath(id,pageSlug)+'/orders',{quote_id,request_id,...extra});
 if(result.data?.order_access_token) rememberOrderAccessToken(result.data.order_no,result.data.order_access_token);
 return result;
}
const accessHeaders=(no:string)=>{const token=getOrderAccessToken(no);return token?{'X-Order-Access-Token':token}:undefined};
export const getSocial=(no:string,item_id?:number)=>api.getSilent<SocialOrder>(`/orders/${encodeURIComponent(no)}/social`,{item_id},accessHeaders(no));
export const actSocial=(no:string,action:'cancel'|'refill',request_id:string,item_id?:number)=>api.post<SocialOrder>(`/orders/${encodeURIComponent(no)}/social/${action}`,{request_id,item_id},accessHeaders(no));
export function socialLineCount(value:string,policy:'all'|'nonempty'='nonempty'):number{return policy==='all'?value.split('\n').length:value.split('\n').filter(line=>line.trim()!=='').length}
export function socialSchemaSupported(schema:SocialSchema):boolean{
 const types=['text','url','username','integer','lines','date','enum'];
 return schema?.version===1 && Array.isArray(schema.fields) && schema.fields.length>0 && new Set(schema.fields.map(f=>f.key)).size===schema.fields.length && schema.fields.every(f=>!!f.key && types.includes(f.type)) && ['explicit','derived_lines','absent','range_per_event'].includes(schema.quantity?.mode);
}

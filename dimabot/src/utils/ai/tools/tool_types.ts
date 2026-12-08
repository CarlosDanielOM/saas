/**
 * Types shared by the AI tools.
 */

export interface IStreamerData {
    user_id?: string;
    name?: string;
    plan_tier?: 'free' | 'premium' | 'pro';
    polar_sh_customer_id?: string;
    bot_token?: string;
    [key: string]: any;
}

/**
 * Context passed to a tool when executing
 */
export interface IToolContext {
    name: string;
    context: any;
}
